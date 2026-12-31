// Package media reads the video and audio of a camera.
package media

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/pion/rtp"
)

// Problem codes of a camera, as in api/openapi.yaml.
const (
	ProblemLogin     = "login_failed"
	ProblemNoRoute   = "no_route"
	ProblemBadStream = "bad_stream"
)

// SourceError says why a camera does not work.
type SourceError struct {
	Code string
	Err  error
}

func (e *SourceError) Error() string { return e.Code + ": " + e.Err.Error() }
func (e *SourceError) Unwrap() error { return e.Err }

// Track is one video or audio track. Its codec can change while the camera runs.
type Track struct {
	ID        int
	Video     bool
	ClockRate int
	Codec     codecs.Codec
	// G711 is "mulaw" or "alaw" for the original sound of such a camera. It is only for WebRTC, its
	// Codec is nil, and the same sound comes as AAC on another track.
	G711 string
}

// Files returns the tracks that files and HLS can hold.
func Files(tracks []*Track) []*Track {
	var list []*Track
	for _, t := range tracks {
		if t.Codec != nil {
			list = append(list, t)
		}
	}
	return list
}

// Frame is one picture, or one piece of audio. Nobody may change it, because all
// readers of a camera get the same one.
type Frame struct {
	Track *Track
	// Key says that a player can start here.
	Key bool
	// PTS and DTS count in the clock rate of the track.
	PTS, DTS int64
	// Time is when the frame arrived. Clocks of cameras are often wrong.
	Time time.Time
	// Units are the NAL units of a picture, or one audio frame.
	Units [][]byte
}

// Source is the address of one stream of a camera.
type Source struct {
	URL      string
	Username string
	Password string
	UDP      bool
	Basic    bool // the password may go out in readable form
}

// Reader gets what a camera sends. Its functions run in the network loop, so they must not block.
type Reader interface {
	Start(tracks []*Track)
	Frame(*Frame)
}

type oneByOne struct {
	Reader
	mutex sync.Mutex
}

func (o *oneByOne) Frame(f *Frame) {
	o.mutex.Lock()
	defer o.mutex.Unlock()
	o.Reader.Frame(f)
}

// Run connects and reads until the connection ends or ctx is done. The error is never nil.
func (s Source) Run(ctx context.Context, r Reader) error {
	u, err := s.address()
	if err != nil {
		return &SourceError{ProblemBadStream, err}
	}
	protocol := gortsplib.ProtocolTCP
	if s.UDP {
		protocol = gortsplib.ProtocolUDP
	}
	c := &gortsplib.Client{
		Scheme: u.Scheme, Host: u.Host, Protocol: &protocol, UserAgent: "jiris",
		ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		// Lost packets are normal on Wi-Fi. The picture is whole again at the next key frame.
		OnPacketsLost: func(uint64) {}, OnDecodeError: func(error) {},
	}
	// Any device that takes the address of a camera could ask for a readable password, and would get it.
	if u.Scheme == "rtsp" && !s.Basic {
		c.AllowedAuthMethods = []auth.Method{auth.MethodDigestMD5, auth.MethodDigestSHA256}
	}
	if err := c.Start(); err != nil {
		return classify(err)
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, c.Close)
	defer stop()

	desc, _, err := c.Describe(u)
	if err != nil {
		return classify(err)
	}
	// The sound can come from ffmpeg, so from another goroutine. It ends before Run returns.
	r = &oneByOne{Reader: r}
	sound, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	defer running.Wait()
	defer cancel()
	tracks, err := s.setup(sound, &running, c, desc, r)
	if err != nil {
		return err
	}
	r.Start(tracks)
	if _, err := c.Play(nil); err != nil {
		return classify(err)
	}
	err = c.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return classify(err)
}

func (s Source) address() (*base.URL, error) {
	raw, err := url.Parse(s.URL)
	if err != nil {
		return nil, errors.New("not an address") // the text of err can hold a password
	}
	if raw.Scheme != "rtsp" && raw.Scheme != "rtsps" {
		return nil, fmt.Errorf("%q is not rtsp or rtsps", raw.Scheme)
	}
	if s.Username != "" {
		raw.User = url.UserPassword(s.Username, s.Password)
	}
	if raw.Port() == "" {
		port := "554"
		if raw.Scheme == "rtsps" {
			port = "322"
		}
		raw.Host = raw.Host + ":" + port
	}
	return base.ParseURL(raw.String())
}

func classify(err error) error {
	var status liberrors.ErrClientBadStatusCode
	code := ProblemNoRoute
	if errors.As(err, &status) {
		code = ProblemBadStream
		if status.Code == base.StatusUnauthorized || status.Code == base.StatusForbidden {
			code = ProblemLogin
		}
	} else if strings.Contains(err.Error(), "allowed by AllowedMethods") {
		return &SourceError{ProblemLogin, errors.New("the camera wants the password in readable form (Basic). Allow it with basic_login only when no stranger is in this network")}
	} else if strings.Contains(err.Error(), "authentication") {
		code = ProblemLogin
	}
	return &SourceError{code, err}
}

// setup asks for the first video track and the first audio track that JIris knows.
func (s Source) setup(ctx context.Context, running *sync.WaitGroup, c *gortsplib.Client, desc *description.Session, r Reader) ([]*Track, error) {
	var tracks []*Track
	add := func(m *description.Media, f format.Format, video bool, codec codecs.Codec) (*Track, error) {
		if _, err := c.Setup(desc.BaseURL, m, 0, 0); err != nil {
			return nil, classify(err)
		}
		t := &Track{ID: len(tracks) + 1, Video: video, ClockRate: f.ClockRate(), Codec: codec}
		tracks = append(tracks, t)
		return t, nil
	}

	var f264 *format.H264
	var f265 *format.H265
	if m := desc.FindFormat(&f264); m != nil {
		sps, pps := f264.SafeParams()
		t, err := add(m, f264, true, &codecs.H264{SPS: sps, PPS: pps})
		if err != nil {
			return nil, err
		}
		if err := readH264(c, m, f264, t, r); err != nil {
			return nil, &SourceError{ProblemBadStream, err}
		}
	} else if m := desc.FindFormat(&f265); m != nil {
		vps, sps, pps := f265.SafeParams()
		t, err := add(m, f265, true, &codecs.H265{VPS: vps, SPS: sps, PPS: pps})
		if err != nil {
			return nil, err
		}
		if err := readH265(c, m, f265, t, r); err != nil {
			return nil, &SourceError{ProblemBadStream, err}
		}
	} else {
		return nil, &SourceError{ProblemBadStream, errors.New("no H.264 or H.265 video")}
	}

	// A camera with strange audio still has good video, so audio errors do not stop it.
	var aac *format.MPEG4Audio
	var opus *format.Opus
	var g711 *format.G711
	if m := desc.FindFormat(&aac); m != nil && aac.Config != nil {
		if dec, err := aac.CreateDecoder(); err == nil {
			if t, err := add(m, aac, false, &codecs.MPEG4Audio{Config: *aac.Config}); err == nil {
				c.OnPacketRTP(m, aac, func(pkt *rtp.Packet) {
					pts, ok := c.PacketPTS(m, pkt)
					units, err := dec.Decode(pkt)
					if !ok || err != nil {
						return
					}
					now := time.Now()
					for i, unit := range units {
						at := pts + int64(i)*1024
						r.Frame(&Frame{Track: t, Key: true, PTS: at, DTS: at, Time: now, Units: [][]byte{unit}})
					}
				})
			}
		}
	} else if m := desc.FindFormat(&opus); m != nil {
		if dec, err := opus.CreateDecoder(); err == nil {
			if t, err := add(m, opus, false, &codecs.Opus{ChannelCount: opus.ChannelCount}); err == nil {
				c.OnPacketRTP(m, opus, func(pkt *rtp.Packet) {
					pts, ok := c.PacketPTS(m, pkt)
					unit, err := dec.Decode(pkt)
					if ok && err == nil {
						r.Frame(&Frame{Track: t, Key: true, PTS: pts, DTS: pts, Time: time.Now(), Units: [][]byte{unit}})
					}
				})
			}
		}
	}
	if m := desc.FindFormat(&g711); len(tracks) == 1 && m != nil && g711.ChannelCount <= 2 {
		kind := "alaw"
		if g711.MULaw {
			kind = "mulaw"
		}
		if t, err := add(m, g711, false, nil); err == nil {
			t.G711 = kind
			aac := &Track{ID: len(tracks) + 1, ClockRate: aacRate, Codec: &codecs.MPEG4Audio{Config: soundConfig}}
			tracks = append(tracks, aac)
			var from atomic.Int64 // the time of the first piece, in samples of the AAC
			from.Store(-1)
			put := toAAC(ctx, running, kind, g711.SampleRate, g711.ChannelCount, func(pts int64, unit []byte) {
				at := from.Load() + pts
				r.Frame(&Frame{Track: aac, Key: true, PTS: at, DTS: at, Time: time.Now(), Units: [][]byte{unit}})
			})
			c.OnPacketRTP(m, g711, func(pkt *rtp.Packet) {
				pts, ok := c.PacketPTS(m, pkt)
				if !ok || len(pkt.Payload) == 0 {
					return
				}
				from.CompareAndSwap(-1, max(pts*aacRate/int64(t.ClockRate), 0))
				put(pkt.Payload)
				r.Frame(&Frame{Track: t, Key: true, PTS: pts, DTS: pts, Time: time.Now(), Units: [][]byte{pkt.Payload}})
			})
		}
	}
	return tracks, nil
}

func readH264(c *gortsplib.Client, m *description.Media, f *format.H264, t *Track, r Reader) error {
	dec, err := f.CreateDecoder()
	if err != nil {
		return err
	}
	var order *h264.DTSExtractor
	c.OnPacketRTP(m, f, func(pkt *rtp.Packet) {
		pts, ok := c.PacketPTS(m, pkt)
		units, ts, err := dec.Decode2(pkt)
		if !ok || err != nil {
			return
		}
		pts += int64(int32(ts - pkt.Timestamp)) // the picture can be older than this packet
		old := t.Codec.(*codecs.H264)
		sps, pps := old.SPS, old.PPS
		picture := units[:0:0]
		for _, unit := range units {
			if len(unit) == 0 {
				continue
			}
			switch h264.NALUType(unit[0] & 0x1f) {
			case h264.NALUTypeSPS:
				sps = unit
			case h264.NALUTypePPS:
				pps = unit
			case h264.NALUTypeAccessUnitDelimiter:
			default:
				picture = append(picture, unit)
			}
		}
		if string(sps) != string(old.SPS) || string(pps) != string(old.PPS) {
			t = &Track{ID: t.ID, Video: true, ClockRate: t.ClockRate, Codec: &codecs.H264{SPS: sps, PPS: pps}}
		}
		if len(picture) == 0 || sps == nil || pps == nil {
			return
		}
		key := h264.IsRandomAccess(units)
		if order == nil {
			if !key {
				return
			}
			order = h264.NewDTSExtractor()
		}
		// The extractor needs the parameters, and many cameras send them only in the description.
		dts, err := order.Extract(append([][]byte{sps, pps}, picture...), pts)
		if err != nil {
			order = nil // start again at the next key frame
			return
		}
		r.Frame(&Frame{Track: t, Key: key, PTS: pts, DTS: dts, Time: time.Now(), Units: picture})
	})
	return nil
}

func readH265(c *gortsplib.Client, m *description.Media, f *format.H265, t *Track, r Reader) error {
	dec, err := f.CreateDecoder()
	if err != nil {
		return err
	}
	var order *h265.DTSExtractor
	c.OnPacketRTP(m, f, func(pkt *rtp.Packet) {
		pts, ok := c.PacketPTS(m, pkt)
		units, ts, err := dec.Decode2(pkt)
		if !ok || err != nil {
			return
		}
		pts += int64(int32(ts - pkt.Timestamp))
		old := t.Codec.(*codecs.H265)
		vps, sps, pps := old.VPS, old.SPS, old.PPS
		picture := units[:0:0]
		for _, unit := range units {
			if len(unit) < 2 {
				continue
			}
			switch h265.NALUType((unit[0] >> 1) & 0x3f) {
			case h265.NALUType_VPS_NUT:
				vps = unit
			case h265.NALUType_SPS_NUT:
				sps = unit
			case h265.NALUType_PPS_NUT:
				pps = unit
			case h265.NALUType_AUD_NUT:
			default:
				picture = append(picture, unit)
			}
		}
		if string(vps) != string(old.VPS) || string(sps) != string(old.SPS) || string(pps) != string(old.PPS) {
			t = &Track{ID: t.ID, Video: true, ClockRate: t.ClockRate, Codec: &codecs.H265{VPS: vps, SPS: sps, PPS: pps}}
		}
		if len(picture) == 0 || vps == nil || sps == nil || pps == nil {
			return
		}
		key := h265.IsRandomAccess(units)
		if order == nil {
			if !key {
				return
			}
			order = h265.NewDTSExtractor()
		}
		dts, err := order.Extract(append([][]byte{vps, sps, pps}, picture...), pts)
		if err != nil {
			order = nil
			return
		}
		r.Frame(&Frame{Track: t, Key: key, PTS: pts, DTS: dts, Time: time.Now(), Units: picture})
	})
	return nil
}
