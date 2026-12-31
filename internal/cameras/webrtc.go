package cameras

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/store"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
	samples "github.com/pion/webrtc/v4/pkg/media"
)

// ErrOffer says that the phone and the camera have no video format in common. The app uses HLS then.
var ErrOffer = errors.New("the offer does not fit this camera")

// ErrBusy says that there are enough live connections.
var ErrBusy = errors.New("too many live connections")

// The most WebRTC connections of the whole box, and of one phone, so that one cannot keep the others out.
const maxCalls, maxOwn = 128, 32

// WebRTC gives live video with less than a second of delay.
type WebRTC struct {
	Manager *Manager
	// Stun finds the address of this box as others see it. Empty: only the local network and Tailscale.
	Stun func() []string
	// Allowed says if a token may still watch. Calls of a token that was deleted end.
	Allowed func(owner, cameraID string) bool

	api   *webrtc.API
	mutex sync.Mutex
	calls map[string]*call
}

type call struct {
	owner  string // the token that started it
	stream string // which picture it gets
	pc     *webrtc.PeerConnection
}

// Open gets ready for calls.
func (w *WebRTC) Open() error {
	engine, registry := &webrtc.MediaEngine{}, &interceptor.Registry{}
	if err := engine.RegisterDefaultCodecs(); err != nil {
		return err
	}
	if err := webrtc.RegisterDefaultInterceptors(engine, registry); err != nil {
		return err
	}
	var settings webrtc.SettingEngine
	// Each call has a port of its own. One shared port would know only the networks that were
	// there at the start, and Wi-Fi or Tailscale can come later.
	if err := settings.SetEphemeralUDPPortRange(50000, 50999); err != nil {
		return err
	}
	settings.SetICETimeouts(5*time.Second, 15*time.Second, 2*time.Second)
	w.calls = map[string]*call{}
	w.api = webrtc.NewAPI(webrtc.WithMediaEngine(engine), webrtc.WithInterceptorRegistry(registry), webrtc.WithSettingEngine(settings))
	return nil
}

// Call answers an offer and sends video until the phone hangs up.
func (w *WebRTC) Call(ctx context.Context, owner, cameraID string, sub bool, offer string) (id, answer string, err error) {
	if w.api == nil {
		return "", "", ErrOffer
	}
	id, mine := store.NewID(), &call{owner: owner, stream: cameraID + strconv.FormatBool(sub)}
	if err := w.enter(id, mine); err != nil {
		return "", "", err
	}
	defer func() {
		if err != nil {
			w.forget(id)
		}
	}()
	feed, err := w.Manager.Watch(ctx, cameraID, sub)
	if err != nil {
		return "", "", err
	}
	config := webrtc.Configuration{}
	if w.Stun != nil {
		if servers := w.Stun(); len(servers) > 0 {
			config.ICEServers = []webrtc.ICEServer{{URLs: servers}}
		}
	}
	pc, err := w.api.NewPeerConnection(config)
	if err != nil {
		feed.Close()
		return "", "", err
	}
	fail := func(err error) (string, string, error) {
		feed.Close()
		pc.Close()
		return "", "", err
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return fail(fmt.Errorf("%w: %w", ErrOffer, err))
	}
	out := map[int]*webrtc.TrackLocalStaticSample{}
	for _, t := range feed.Tracks {
		mime := ""
		switch t.Codec.(type) {
		case *codecs.H264:
			mime = webrtc.MimeTypeH264
		case *codecs.H265:
			mime = webrtc.MimeTypeH265
		case *codecs.Opus:
			mime = webrtc.MimeTypeOpus
		}
		switch t.G711 {
		case "mulaw":
			mime = webrtc.MimeTypePCMU
		case "alaw":
			mime = webrtc.MimeTypePCMA
		}
		if mime == "" { // WebRTC has no AAC. Who wants the sound of such a camera uses HLS.
			continue
		}
		track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: mime}, fmt.Sprintf("t%d", t.ID), "jiris")
		if err != nil {
			return fail(err)
		}
		sender, err := pc.AddTrack(track)
		if err != nil {
			return fail(fmt.Errorf("%w: %w", ErrOffer, err))
		}
		go func() { // the statistics of the phone have to be read
			buffer := make([]byte, 1500)
			for {
				if _, _, err := sender.Read(buffer); err != nil {
					return
				}
			}
		}()
		out[t.ID] = track
	}
	sdp, err := pc.CreateAnswer(nil)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", ErrOffer, err))
	}
	gathered, outside := webrtc.GatheringCompletePromise(pc), make(chan struct{}, 1)
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil && c.Typ == webrtc.ICECandidateTypeSrflx {
			select {
			case outside <- struct{}{}:
			default:
			}
		}
	})
	if err := pc.SetLocalDescription(sdp); err != nil {
		return fail(fmt.Errorf("%w: %w", ErrOffer, err))
	}
	select {
	case <-gathered:
	case <-outside:
	// The STUN server does not answer on every network of this box, and the library waits seconds for each.
	// The local addresses are there at once, and they are enough at home.
	case <-time.After(250 * time.Millisecond):
	case <-ctx.Done():
		return fail(ctx.Err())
	}
	w.mutex.Lock()
	replaced := w.calls[id] != mine
	mine.pc = pc
	w.mutex.Unlock()
	if replaced {
		return fail(ErrBusy)
	}
	connected, ended := make(chan struct{}), make(chan struct{})
	var once, end sync.Once
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		switch s {
		case webrtc.PeerConnectionStateConnected:
			once.Do(func() { close(connected) })
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			end.Do(func() { close(ended) })
		}
	})
	go func() {
		check := time.NewTicker(15 * time.Second)
		defer check.Stop()
		for {
			select {
			case <-ended:
				return
			case <-check.C:
				if w.Allowed != nil && !w.Allowed(owner, cameraID) {
					w.forget(id)
					return
				}
			}
		}
	}()
	go func() {
		defer w.forget(id)
		defer feed.Close()
		send(feed, out, connected, ended)
	}()
	return id, pc.LocalDescription().SDP, nil
}

func send(feed *Feed, out map[int]*webrtc.TrackLocalStaticSample, connected, ended <-chan struct{}) {
	select {
	case <-connected:
	case <-ended:
		return
	case <-time.After(20 * time.Second):
		return
	}
	// What waited until now is old. Start with the newest key frame in it.
	var waiting []*media.Frame
	for more := true; more; {
		select {
		case f, ok := <-feed.Frames:
			if !ok {
				return
			}
			if f.Track.Video && f.Key {
				waiting = waiting[:0]
			}
			waiting = append(waiting, f)
		default:
			more = false
		}
	}
	last := map[int]int64{}
	write := func(f *media.Frame) {
		track := out[f.Track.ID]
		if track == nil {
			return
		}
		length := time.Second / 50
		if before, ok := last[f.Track.ID]; ok && f.PTS > before {
			length = time.Duration(f.PTS-before) * time.Second / time.Duration(f.Track.ClockRate)
		}
		last[f.Track.ID] = f.PTS
		data := f.Units[0]
		if f.Track.Video {
			data = AnnexB(f)
		}
		track.WriteSample(samples.Sample{Data: data, Duration: length})
	}
	for _, f := range waiting {
		write(f)
	}
	for {
		select {
		case <-ended:
			return
		case f, ok := <-feed.Frames:
			if !ok {
				return
			}
			write(f)
		}
	}
}

// enter counts a call from its start. A phone watches each picture once: when it asks again, it lost the
// call before, and that one ends.
func (w *WebRTC) enter(id string, c *call) error {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	own := 0
	for name, other := range w.calls {
		if other.owner != c.owner {
			continue
		}
		if own++; other.stream == c.stream {
			own--
			delete(w.calls, name)
			if other.pc != nil {
				go other.pc.Close()
			}
		}
	}
	if len(w.calls) >= maxCalls || own >= maxOwn {
		return ErrBusy
	}
	w.calls[id] = c
	return nil
}

func (w *WebRTC) forget(id string) {
	w.mutex.Lock()
	var pc *webrtc.PeerConnection
	if c := w.calls[id]; c != nil {
		pc = c.pc
	}
	delete(w.calls, id)
	w.mutex.Unlock()
	if pc != nil {
		pc.Close()
	}
}

// HangUp ends a call. Only the token that started it can do that.
func (w *WebRTC) HangUp(id, owner string) error {
	w.mutex.Lock()
	c := w.calls[id]
	w.mutex.Unlock()
	if c == nil || c.owner != owner {
		return store.ErrNotFound
	}
	w.forget(id)
	return nil
}
