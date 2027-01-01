package cameras

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/jail"
	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/store"
	"github.com/bluenviron/gohlslib/v2"
	hls "github.com/bluenviron/gohlslib/v2/pkg/codecs"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

// ErrOffline says that a camera sends no picture now.
var ErrOffline = errors.New("the camera sends no picture")

const (
	idle     = 30 * time.Second // how long something stays ready after its last viewer
	patience = 8 * time.Second  // how long a viewer waits for a camera that is connecting
	maxGroup = 600              // frames that a hub keeps, for cameras with very rare key frames
)

// hub gives the frames of one stream to all who watch it.
type hub struct {
	mutex   sync.Mutex
	tracks  []*media.Track // nil while the camera is not connected
	ready   chan struct{}  // closed when tracks is not nil
	group   []*media.Frame // since the last key frame, so that a new viewer sees a picture at once
	viewers map[*Feed]bool
}

func newHub() *hub { return &hub{ready: make(chan struct{}), viewers: map[*Feed]bool{}} }

// Feed is what one viewer gets. Frames ends when the camera disconnects, or when the viewer is too slow.
type Feed struct {
	Tracks []*media.Track
	Frames chan *media.Frame
	hub    *hub
}

// Start and Frame make a hub a media.Reader.
func (h *hub) Start(tracks []*media.Track) {
	h.mutex.Lock()
	defer h.mutex.Unlock()
	h.tracks, h.group = tracks, nil
	close(h.ready)
}

func (h *hub) Frame(f *media.Frame) {
	h.mutex.Lock()
	defer h.mutex.Unlock()
	if f.Track.Video && f.Key {
		h.group = h.group[:0:0]
	}
	if len(h.group) > 0 || f.Track.Video && f.Key {
		if len(h.group) < maxGroup {
			h.group = append(h.group, f)
		}
	}
	for feed := range h.viewers {
		select {
		case feed.Frames <- f:
		default:
			delete(h.viewers, feed)
			close(feed.Frames)
		}
	}
}

// stop ends all feeds, because the camera disconnected.
func (h *hub) stop() {
	h.mutex.Lock()
	defer h.mutex.Unlock()
	if h.tracks != nil {
		h.tracks, h.group, h.ready = nil, nil, make(chan struct{})
	}
	for feed := range h.viewers {
		delete(h.viewers, feed)
		close(feed.Frames)
	}
}

func (h *hub) count() int {
	h.mutex.Lock()
	defer h.mutex.Unlock()
	return len(h.viewers)
}

// wait returns when the camera sends, or an error when it does not.
func (h *hub) wait(ctx context.Context) error {
	h.mutex.Lock()
	ready := h.ready
	h.mutex.Unlock()
	timeout := time.NewTimer(patience)
	defer timeout.Stop()
	select {
	case <-ready:
		return nil
	case <-timeout.C:
		return ErrOffline
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *hub) watch(ctx context.Context) (*Feed, error) {
	if err := h.wait(ctx); err != nil {
		return nil, err
	}
	h.mutex.Lock()
	defer h.mutex.Unlock()
	if h.tracks == nil {
		return nil, ErrOffline
	}
	feed := &Feed{Tracks: h.tracks, Frames: make(chan *media.Frame, maxGroup+300), hub: h}
	for _, f := range h.group {
		feed.Frames <- f
	}
	h.viewers[feed] = true
	return feed, nil
}

// Close ends a feed. It can be called twice.
func (f *Feed) Close() {
	f.hub.mutex.Lock()
	defer f.hub.mutex.Unlock()
	if f.hub.viewers[f] {
		delete(f.hub.viewers, f)
		close(f.Frames)
	}
}

func (m *Manager) camera(id string) (*camera, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	c := m.running[id]
	if c == nil {
		return nil, store.ErrNotFound
	}
	if !c.settings.Enabled {
		return nil, ErrOffline
	}
	return c, nil
}

// Watch follows a camera live. sub asks for the small stream. A camera without one gives the main stream.
func (m *Manager) Watch(ctx context.Context, id string, sub bool) (*Feed, error) {
	c, err := m.camera(id)
	if err != nil {
		return nil, err
	}
	return m.hub(c, sub).watch(ctx)
}

// hub finds the hub of a stream. It connects the small stream when nobody watched it until now.
func (m *Manager) hub(c *camera, sub bool) *hub {
	if !sub || c.settings.Sub == nil || c.settings.Sub.URL == "" {
		return c.main
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.subUsed = time.Now()
	if !c.subRuns {
		c.subRuns = true
		go m.runSub(c)
	}
	return c.sub
}

// silent leaves out the sound, for cameras whose owner does not want it.
type silent struct{ *hub }

func (s silent) Start(tracks []*media.Track) { s.hub.Start(onlyVideo(tracks)) }
func (s silent) Frame(f *media.Frame) {
	if f.Track.Video {
		s.hub.Frame(f)
	}
}

type subReader struct {
	m    *Manager
	c    *camera
	next media.Reader
}

func (r subReader) Start(tracks []*media.Track) {
	for _, t := range tracks {
		if t.Video && t.Codec != nil {
			_, w, h := describe(t.Codec)
			if w > 0 && h > 0 {
				r.c.mutex.Lock()
				changed := r.c.subWidth != w || r.c.subHeight != h
				r.c.subWidth, r.c.subHeight = w, h
				r.c.mutex.Unlock()
				if changed && r.m.SubChanged != nil {
					r.m.SubChanged(r.c.settings.ID)
				}
			}
			break
		}
	}
	r.next.Start(tracks)
}

func (r subReader) Frame(f *media.Frame) { r.next.Frame(f) }

func (m *Manager) runSub(c *camera) {
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	go func() { // ends the connection when nobody watches any more
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			c.mutex.Lock()
			if c.sub.count() > 0 {
				c.subUsed = time.Now()
			}
			if time.Since(c.subUsed) > idle {
				c.subRuns = false
				c.mutex.Unlock()
				cancel()
				return
			}
			c.mutex.Unlock()
		}
	}()
	s := c.settings
	src := media.Source{URL: s.Sub.URL, Username: s.Username, Password: s.Password, UDP: s.Sub.Transport == "udp", Basic: s.Sub.BasicLogin}
	reader := media.Reader(c.sub)
	if !s.Audio {
		reader = silent{c.sub}
	}
	reader = subReader{m: m, c: c, next: reader}
	for wait := time.Second; ctx.Err() == nil; wait = min(wait*2, 30*time.Second) {
		err := src.Run(ctx, reader)
		c.sub.stop()
		if ctx.Err() == nil {
			slog.Warn("the small stream stopped", "camera", s.ID, "error", err, "next_try", wait)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// --- HLS

type hlsStream struct {
	muxer  *gohlslib.Muxer
	tracks map[int]*gohlslib.Track // by the ID of the camera's track
	used   time.Time               // guarded by Manager.hlsMutex
	ended  bool
}

// ServeHLS answers a request for a playlist or a piece of live video.
func (m *Manager) ServeHLS(w http.ResponseWriter, r *http.Request, id string, sub bool) error {
	key := id + "/" + strconv.FormatBool(sub)
	m.hlsMutex.Lock()
	s := m.hls[key]
	if s != nil && !s.ended {
		s.used = time.Now()
		m.hlsMutex.Unlock()
		s.muxer.Handle(w, r)
		return nil
	}
	m.hlsMutex.Unlock()
	if filepath.Base(r.URL.Path) != "index.m3u8" { // an old piece must not start a new stream
		return store.ErrNotFound
	}
	feed, err := m.Watch(r.Context(), id, sub)
	if err != nil {
		return err
	}
	made, err := newHLS(feed)
	if err != nil {
		feed.Close()
		return err
	}
	m.hlsMutex.Lock()
	if other := m.hls[key]; other != nil && !other.ended { // two phones started at the same moment
		other.used = time.Now()
		m.hlsMutex.Unlock()
		feed.Close()
		made.muxer.Close()
		other.muxer.Handle(w, r)
		return nil
	}
	if m.hls == nil {
		m.hls = map[string]*hlsStream{}
	}
	m.hls[key] = made
	m.hlsMutex.Unlock()
	go m.feedHLS(key, made, feed)
	made.muxer.Handle(w, r)
	return nil
}

func newHLS(feed *Feed) (*hlsStream, error) {
	// Not the low-latency variant: iPhones stop when its parts have different lengths, and the
	// pictures of many cameras do not come evenly. WebRTC is there for a short delay.
	muxer := &gohlslib.Muxer{Variant: gohlslib.MuxerVariantFMP4, SegmentCount: 5, SegmentMinDuration: time.Second}
	tracks := map[int]*gohlslib.Track{}
	for _, t := range feed.Tracks {
		out := &gohlslib.Track{ClockRate: t.ClockRate}
		switch c := t.Codec.(type) {
		case *codecs.H264:
			out.Codec = &hls.H264{SPS: c.SPS, PPS: c.PPS}
		case *codecs.H265:
			out.Codec = &hls.H265{VPS: c.VPS, SPS: c.SPS, PPS: c.PPS}
		case *codecs.MPEG4Audio:
			out.Codec = &hls.MPEG4Audio{Config: c.Config}
		case *codecs.Opus:
			out.Codec = &hls.Opus{ChannelCount: c.ChannelCount}
		default:
			continue
		}
		muxer.Tracks, tracks[t.ID] = append(muxer.Tracks, out), out
	}
	return &hlsStream{muxer: muxer, tracks: tracks, used: time.Now()}, muxer.Start()
}

func (m *Manager) feedHLS(key string, s *hlsStream, feed *Feed) {
	defer func() {
		feed.Close()
		m.hlsMutex.Lock()
		s.ended = true
		if m.hls[key] == s {
			delete(m.hls, key)
		}
		m.hlsMutex.Unlock()
		s.muxer.Close()
	}()
	check := time.NewTicker(5 * time.Second)
	defer check.Stop()
	for {
		select {
		case f, ok := <-feed.Frames:
			if !ok {
				return
			}
			if err := writeHLS(s.muxer, s.tracks[f.Track.ID], f); err != nil {
				slog.Warn("live video stopped", "stream", key, "error", err)
				return
			}
		case <-check.C:
			m.hlsMutex.Lock()
			unused := time.Since(s.used) > idle
			m.hlsMutex.Unlock()
			if unused {
				return
			}
		}
	}
}

func writeHLS(muxer *gohlslib.Muxer, t *gohlslib.Track, f *media.Frame) error {
	if t == nil {
		return nil
	}
	switch c := f.Track.Codec.(type) {
	case *codecs.H264:
		units := f.Units
		if f.Key {
			units = append([][]byte{c.SPS, c.PPS}, units...)
		}
		return muxer.WriteH264(t, f.Time, f.PTS, units)
	case *codecs.H265:
		units := f.Units
		if f.Key {
			units = append([][]byte{c.VPS, c.SPS, c.PPS}, units...)
		}
		return muxer.WriteH265(t, f.Time, f.PTS, units)
	case *codecs.MPEG4Audio:
		return muxer.WriteMPEG4Audio(t, f.Time, f.PTS, f.Units)
	case *codecs.Opus:
		return muxer.WriteOpus(t, f.Time, f.PTS, f.Units)
	}
	return nil
}

// --- pictures

// AnnexB is a picture in the form that decoders and WebRTC read: each unit after a start code.
func AnnexB(f *media.Frame) []byte {
	var out bytes.Buffer
	put := func(units ...[]byte) {
		for _, unit := range units {
			out.Write([]byte{0, 0, 0, 1})
			out.Write(unit)
		}
	}
	if f.Key {
		switch c := f.Track.Codec.(type) {
		case *codecs.H264:
			put(c.SPS, c.PPS)
		case *codecs.H265:
			put(c.VPS, c.SPS, c.PPS)
		}
	}
	put(f.Units...)
	return out.Bytes()
}

// Snapshot makes a JPEG of now, or of a moment in the recordings when at is not zero.
func (m *Manager) Snapshot(ctx context.Context, id string, width int, at time.Time) ([]byte, error) {
	var format string
	var in []byte
	var skip time.Duration
	if at.IsZero() {
		c, err := m.camera(id)
		if err != nil {
			return nil, err
		}
		if err := c.main.wait(ctx); err != nil {
			return nil, err
		}
		var key *media.Frame
		for deadline := time.Now().Add(patience); key == nil; { // the first key frame can take a moment
			c.main.mutex.Lock()
			if len(c.main.group) > 0 {
				key = c.main.group[0]
			}
			c.main.mutex.Unlock()
			if key == nil {
				if time.Now().After(deadline) {
					return nil, ErrOffline
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		format = "h264"
		if _, ok := key.Track.Codec.(*codecs.H265); ok {
			format = "hevc"
		}
		in = AnnexB(key)
	} else {
		segments, err := m.Segments(ctx, id, at, at.Add(time.Millisecond))
		if err != nil {
			return nil, err
		}
		if len(segments) == 0 {
			return nil, store.ErrNotFound
		}
		seg := segments[0]
		file, err := m.File(ctx, seg)
		if err != nil {
			return nil, store.ErrNotFound
		}
		defer file.Close()
		// From the key frame before the moment to one part after it. The moment can be later
		// than the last picture of its own part.
		var first, end int64
		var keyAt, now time.Time = seg.Start, seg.Start
		for _, p := range seg.Parts {
			past := now.After(at)
			if p.Key && !past {
				first, keyAt = p.Offset, now
			}
			end, now = p.Offset+p.Size, now.Add(p.Duration)
			if past {
				break
			}
		}
		format, skip = "mp4", max(0, at.Sub(keyAt))
		if in, err = readAll(file, seg.InitSize, first, end); err != nil {
			return nil, err
		}
	}
	select {
	case m.pictures() <- struct{}{}:
		defer func() { <-m.pictures() }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	picture, err := decode(ctx, format, in, width, skip)
	if err == nil && len(picture) == 0 && skip > 0 { // the recording ends here
		picture, err = decode(ctx, format, in, width, 0)
	}
	if err == nil && len(picture) == 0 {
		err = store.ErrNotFound
	}
	return picture, err
}

// readAll reads the start of a file and one range of it.
func readAll(file io.ReaderAt, start, from, to int64) ([]byte, error) {
	data := make([]byte, start+to-from)
	if _, err := file.ReadAt(data[:start], 0); err != nil {
		return nil, err
	}
	_, err := file.ReadAt(data[start:], from)
	return data, err
}

// decode makes a JPEG of the first picture after skip. No picture is no error.
func decode(ctx context.Context, format string, in []byte, width int, skip time.Duration) ([]byte, error) {
	// Decoding must not take time from recording.
	args := []string{"-n", "10", "ffmpeg", "-v", "error", "-threads", "1", "-f", format, "-i", "pipe:0"}
	if skip > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", skip.Seconds()))
	}
	size := "iw:ih"
	if width > 0 {
		size = fmt.Sprintf("'min(%d,iw)':-2", width)
	}
	// JPEG uses the full range of colors, cameras mostly do not.
	args = append(args, "-frames:v", "1", "-vf", "scale="+size+":out_range=pc,format=yuvj420p")
	cmd := exec.CommandContext(ctx, "nice", append(args, "-f", "mjpeg", "-q:v", "4", "pipe:1")...)
	var out, problem bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(in), &out, &problem
	err := jail.Start(cmd, jail.Files{})
	if err == nil {
		err = cmd.Wait()
	}
	if err != nil && out.Len() == 0 {
		return nil, fmt.Errorf("cannot make a picture: %w: %s", err, problem.String())
	}
	return out.Bytes(), nil
}

func (m *Manager) pictures() chan struct{} {
	m.once.Do(func() { m.slots = make(chan struct{}, 2) })
	return m.slots
}

var _ media.Reader = (*hub)(nil)
