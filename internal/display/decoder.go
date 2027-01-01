package display

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/direct"
	"github.com/Kron00/jiris/internal/jail"
)

const (
	maxRecordSize       = 32 << 20
	decoderReadTimeout  = 20 * time.Second
	mainUpgradeDelay    = 2 * time.Second
	mainFirstFrameLimit = 8 * time.Second
	mainWarmupDuration  = 3 * time.Second
	mainMinFPS          = 5.0
	mainLagFrameLimit   = 12
	mainSustainedWindow = 3 * time.Second
	mainStdinStallLimit = 1200 * time.Millisecond
)

// VideoFilter returns the exact ffmpeg aspect-fill BGR0 filter chain for target tile size DW x DH.
func VideoFilter(dw, dh int) string {
	return fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase,format=bgr0,crop=%d:%d:(iw-%d)/2:(ih-%d)/2,setsar=1",
		dw, dh, dw, dh, dw, dh)
}

// StreamOpener opens a live direct stream for a camera ("sub" or "main").
type StreamOpener interface {
	OpenLiveStream(ctx context.Context, cameraID, stream string) (io.ReadCloser, error)
}

// DecodedFrame is delivered when a decoder produces a new raw BGR0 frame.
type DecodedFrame struct {
	CameraID string
	Stream   string // "sub" or "main"
	Width    int
	Height   int
	Pix      []byte // immutable snapshot owned by caller/slot
}

// VideoSettingsHeader is parsed from a direct.VideoSettings record.
type VideoSettingsHeader struct {
	Format string   // "h264" or "hevc"
	Params [][]byte // SPS/PPS or VPS/SPS/PPS
}

// ParseVideoSettings parses a Kind=1 (VideoSettings) direct stream record payload.
func ParseVideoSettings(payload []byte) (VideoSettingsHeader, error) {
	if len(payload) < 4 {
		return VideoSettingsHeader{}, errors.New("video settings too short")
	}
	var format string
	switch string(payload[:4]) {
	case "avc1":
		format = "h264"
	case "hvc1":
		format = "hevc"
	default:
		return VideoSettingsHeader{}, fmt.Errorf("unsupported video codec %q", string(payload[:4]))
	}
	rest := payload[4:]
	var params [][]byte
	for len(rest) > 0 {
		if len(rest) < 2 {
			return VideoSettingsHeader{}, errors.New("truncated parameter set length")
		}
		n := int(binary.BigEndian.Uint16(rest[:2]))
		rest = rest[2:]
		if n == 0 || n > len(rest) {
			return VideoSettingsHeader{}, errors.New("invalid parameter set length")
		}
		ps := make([]byte, n)
		copy(ps, rest[:n])
		params = append(params, ps)
		rest = rest[n:]
	}
	if len(params) == 0 {
		return VideoSettingsHeader{}, errors.New("video settings has no parameter sets")
	}
	return VideoSettingsHeader{Format: format, Params: params}, nil
}

func sameVideoSettings(a, b VideoSettingsHeader) bool {
	if a.Format != b.Format || len(a.Params) != len(b.Params) {
		return false
	}
	for i := range a.Params {
		if !bytes.Equal(a.Params[i], b.Params[i]) {
			return false
		}
	}
	return true
}

// AppendAnnexB converts a Kind=2 (Picture) direct stream payload into Annex-B NAL units,
// prepending parameter sets on keyframes.
func AppendAnnexB(dst []byte, settings VideoSettingsHeader, key bool, payload []byte) ([]byte, error) {
	startCode := []byte{0, 0, 0, 1}
	if key {
		for _, ps := range settings.Params {
			dst = append(dst, startCode...)
			dst = append(dst, ps...)
		}
	}
	rest := payload
	for len(rest) > 0 {
		if len(rest) < 4 {
			return dst, errors.New("truncated NAL unit length")
		}
		n := int(binary.BigEndian.Uint32(rest[:4]))
		rest = rest[4:]
		if n == 0 || n > len(rest) {
			return dst, errors.New("invalid NAL unit length")
		}
		dst = append(dst, startCode...)
		dst = append(dst, rest[:n]...)
		rest = rest[n:]
	}
	return dst, nil
}

// DirectRecord is one parsed record from application/x-jiris-stream.
type DirectRecord struct {
	Kind      byte
	Flags     byte
	Timestamp int64 // microseconds since Unix epoch
	Payload   []byte
}

// ReadDirectRecord reads one 16-byte-headed record from r, reusing buf when large enough.
func ReadDirectRecord(r io.Reader, buf []byte) (DirectRecord, []byte, error) {
	var head [direct.Head]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return DirectRecord{}, buf, err
	}
	size := int(binary.BigEndian.Uint32(head[4:8]))
	if size < 0 || size > maxRecordSize {
		return DirectRecord{}, buf, fmt.Errorf("record size %d out of bounds", size)
	}
	if cap(buf) < size {
		buf = make([]byte, size)
	}
	payload := buf[:size]
	if size > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return DirectRecord{}, buf, err
		}
	}
	return DirectRecord{
		Kind:      head[0],
		Flags:     head[1],
		Timestamp: int64(binary.BigEndian.Uint64(head[8:16])),
		Payload:   payload,
	}, buf, nil
}

// MainHealthMonitor tracks whether software CPU decoding of a single camera's main stream
// is keeping up with live video or needs to fall back to the sub-stream.
type MainHealthMonitor struct {
	startedAt     time.Time
	firstOutAt    time.Time
	inTimes       []time.Time
	outTimes      []time.Time
	inCount       int64
	outCount      int64
	lagSince      time.Time
	lowFPSSince   time.Time
	maxStdinStall time.Duration

	// Configurable thresholds (defaults used when zero).
	FirstFrameLimit time.Duration
	Warmup          time.Duration
	MinFPS          float64
	LagFrames       int64
	SustainedWindow time.Duration
	StdinStallLimit time.Duration
}

// NewMainHealthMonitor creates a monitor anchored at now.
func NewMainHealthMonitor(now time.Time) *MainHealthMonitor {
	return &MainHealthMonitor{
		startedAt:       now,
		FirstFrameLimit: mainFirstFrameLimit,
		Warmup:          mainWarmupDuration,
		MinFPS:          mainMinFPS,
		LagFrames:       mainLagFrameLimit,
		SustainedWindow: mainSustainedWindow,
		StdinStallLimit: mainStdinStallLimit,
	}
}

// RecordInput records an encoded video frame arriving from jirisd and how long writing it
// to ffmpeg's stdin blocked.
func (m *MainHealthMonitor) RecordInput(now time.Time, writeDur time.Duration) {
	m.inCount++
	m.inTimes = appendTrim(m.inTimes, now, m.window())
	if writeDur > m.maxStdinStall {
		m.maxStdinStall = writeDur
	}
}

// RecordOutput records a decoded BGR0 frame emerging from ffmpeg.
func (m *MainHealthMonitor) RecordOutput(now time.Time) {
	if m.firstOutAt.IsZero() {
		m.firstOutAt = now
	}
	m.outCount++
	m.outTimes = appendTrim(m.outTimes, now, m.window())
}

func (m *MainHealthMonitor) window() time.Duration {
	if m.SustainedWindow > 0 {
		return m.SustainedWindow
	}
	return mainSustainedWindow
}

// ShouldFallback returns (true, reason) when software decode cannot keep up on main.
func (m *MainHealthMonitor) ShouldFallback(now time.Time) (bool, string) {
	firstLimit := m.FirstFrameLimit
	if firstLimit <= 0 {
		firstLimit = mainFirstFrameLimit
	}
	if m.firstOutAt.IsZero() {
		if now.Sub(m.startedAt) >= firstLimit {
			return true, "main stream timed out before first frame"
		}
		return false, ""
	}

	warmup := m.Warmup
	if warmup <= 0 {
		warmup = mainWarmupDuration
	}
	if now.Sub(m.firstOutAt) < warmup {
		return false, ""
	}

	win := m.window()
	m.inTimes = trimWindow(m.inTimes, now, win)
	m.outTimes = trimWindow(m.outTimes, now, win)

	// Sustained frame backlog (encoder sending faster than software decoder drains).
	lagLimit := m.LagFrames
	if lagLimit <= 0 {
		lagLimit = mainLagFrameLimit
	}
	if m.inCount-m.outCount >= lagLimit {
		if m.lagSince.IsZero() {
			m.lagSince = now
		}
		if now.Sub(m.lagSince) >= win {
			return true, fmt.Sprintf("sustained decode backlog (%d frames)", m.inCount-m.outCount)
		}
	} else {
		m.lagSince = time.Time{}
	}

	// Low decoded FPS (< 5 fps) while camera/stream is supplying frames faster or stdin stalled.
	// A healthy 4 fps camera with zero backlog and zero stdin stall is NOT penalized.
	minFPS := m.MinFPS
	if minFPS <= 0 {
		minFPS = mainMinFPS
	}
	stallLimit := m.StdinStallLimit
	if stallLimit <= 0 {
		stallLimit = mainStdinStallLimit
	}
	winSec := win.Seconds()
	outFPS := float64(len(m.outTimes)) / winSec
	inFPS := float64(len(m.inTimes)) / winSec
	droppingBehind := outFPS < minFPS && (inFPS > outFPS*1.25+0.5 || m.maxStdinStall >= stallLimit || m.inCount-m.outCount >= 4)
	if droppingBehind {
		if m.lowFPSSince.IsZero() {
			m.lowFPSSince = now
		}
		if now.Sub(m.lowFPSSince) >= win {
			return true, fmt.Sprintf("software decode %.1f fps (input %.1f fps)", outFPS, inFPS)
		}
	} else {
		m.lowFPSSince = time.Time{}
		if m.maxStdinStall < stallLimit {
			m.maxStdinStall = 0
		}
	}
	return false, ""
}

func appendTrim(ts []time.Time, now time.Time, win time.Duration) []time.Time {
	ts = append(ts, now)
	return trimWindow(ts, now, win)
}

func trimWindow(ts []time.Time, now time.Time, win time.Duration) []time.Time {
	cutoff := now.Add(-win)
	i := 0
	for i < len(ts) && ts[i].Before(cutoff) {
		i++
	}
	if i > 0 {
		copy(ts, ts[i:])
		ts = ts[:len(ts)-i]
	}
	return ts
}

// DecodeMetricKind identifies decoder health telemetry emitted to MainHealthMonitor.
type DecodeMetricKind int

const (
	MetricInput DecodeMetricKind = iota
	MetricOutput
	MetricReconnect
)

// MetricFunc receives input/output/reconnect telemetry from a running decoder.
type MetricFunc func(kind DecodeMetricKind, dur time.Duration)

// ResetConnection clears per-connection backlog, FPS window, and stall counters on
// stream reconnect so residual pipeline frames from an earlier connection never
// accumulate into a false permanent fallback to the sub-stream.
func (m *MainHealthMonitor) ResetConnection(now time.Time) {
	m.inCount = 0
	m.outCount = 0
	m.inTimes = m.inTimes[:0]
	m.outTimes = m.outTimes[:0]
	m.lagSince = time.Time{}
	m.lowFPSSince = time.Time{}
	m.maxStdinStall = 0
	if !m.firstOutAt.IsZero() {
		// Re-arm warmup window after a reconnect so initial probe frames do not trip low-FPS.
		m.firstOutAt = now
	}
}

// DecoderFactory starts one streaming decoder for (cameraID, stream, width, height).
// Tests can replace this to avoid spawning real ffmpeg processes.
type DecoderFactory func(ctx context.Context, cameraID, stream string, width, height int, onFrame func(DecodedFrame), onMetrics MetricFunc) error

// JailedFFmpegDecoder returns a DecoderFactory backed by StreamOpener + jailed software ffmpeg.
// Never uses VAAPI or any graphics device in the jail.
func JailedFFmpegDecoder(opener StreamOpener) DecoderFactory {
	return func(ctx context.Context, cameraID, stream string, width, height int, onFrame func(DecodedFrame), onMetrics MetricFunc) error {
		return runStreamDecodeLoop(ctx, opener, cameraID, stream, width, height, onFrame, onMetrics)
	}
}

func runStreamDecodeLoop(ctx context.Context, opener StreamOpener, cameraID, stream string, width, height int, onFrame func(DecodedFrame), onMetrics MetricFunc) error {
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		started := time.Now()
		err := decodeOneConnection(ctx, opener, cameraID, stream, width, height, onFrame, onMetrics)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			slog.Debug("display decoder stopped", "camera", cameraID, "stream", stream, "error", err)
		}
		if time.Since(started) > 10*time.Second {
			backoff = 500 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
	return ctx.Err()
}

func decodeOneConnection(ctx context.Context, opener StreamOpener, cameraID, stream string, width, height int, onFrame func(DecodedFrame), onMetrics MetricFunc) error {
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	body, err := opener.OpenLiveStream(connCtx, cameraID, stream)
	if err != nil {
		return err
	}
	defer body.Close()
	if onMetrics != nil {
		onMetrics(MetricReconnect, 0)
	}

	var (
		recBuf   []byte
		annexBuf []byte
		settings VideoSettingsHeader
		hasSet   bool
		haveKey  bool
		proc     *ffmpegProc
	)
	defer func() {
		if proc != nil {
			proc.close(connCtx.Err() == nil)
		}
	}()

	threads := 1
	if stream == "main" {
		threads = min(2, max(1, runtime.NumCPU()))
	}

	for connCtx.Err() == nil {
		rec, nextBuf, err := ReadDirectRecord(body, recBuf)
		recBuf = nextBuf
		if err != nil {
			return err
		}
		switch rec.Kind {
		case direct.VideoSettings:
			parsed, err := ParseVideoSettings(rec.Payload)
			if err != nil {
				return err
			}
			if !hasSet || !sameVideoSettings(settings, parsed) {
				if proc != nil {
					proc.close(false)
					proc = nil
					if onMetrics != nil {
						onMetrics(MetricReconnect, 0)
					}
				}
				settings, hasSet, haveKey = parsed, true, false
				proc, err = startJailedFFmpeg(connCtx, cameraID, stream, settings.Format, width, height, threads, func(pix []byte) {
					if onMetrics != nil {
						onMetrics(MetricOutput, 0)
					}
					if onFrame != nil {
						onFrame(DecodedFrame{
							CameraID: cameraID,
							Stream:   stream,
							Width:    width,
							Height:   height,
							Pix:      pix,
						})
					}
				}, cancel)
				if err != nil {
					slog.Warn("failed to start display ffmpeg decoder", "camera", cameraID, "stream", stream, "error", err)
					return err
				}
			}
		case direct.Picture:
			if !hasSet || proc == nil {
				continue
			}
			key := rec.Flags&direct.Key != 0
			if !haveKey {
				if !key {
					continue
				}
				haveKey = true
			}
			annexBuf, err = AppendAnnexB(annexBuf[:0], settings, key, rec.Payload)
			if err != nil {
				return err
			}
			t0 := time.Now()
			if _, err := proc.stdin.Write(annexBuf); err != nil {
				return err
			}
			if onMetrics != nil {
				onMetrics(MetricInput, time.Since(t0))
			}
		case direct.End:
			return nil
		default:
			// Ignore sound or unknown record kinds per docs/stream.md.
		}
	}
	return connCtx.Err()
}

// ffmpegArgs builds the nice+ffmpeg invocation for software decoding into raw BGR0.
// Input, output, and filter threads are explicitly bounded so 9+ camera grids stay
// well below jiris-display.service's TasksMax budget even on high-core-count CPUs.
func ffmpegArgs(format string, width, height, threads int) []string {
	return []string{
		"-n", "10", "ffmpeg", "-v", "error", "-nostdin",
		"-threads", strconv.Itoa(threads),
		"-filter_threads", "1",
		"-filter_complex_threads", "1",
		"-flags", "low_delay",
		"-probesize", "32768", "-analyzeduration", "0",
		"-f", format, "-i", "pipe:0",
		"-threads", "1",
		"-an", "-sn", "-dn", "-fps_mode", "passthrough",
		"-vf", VideoFilter(width, height),
		"-f", "rawvideo", "-pix_fmt", "bgr0", "pipe:1",
	}
}

type ffmpegProc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	cancel context.CancelFunc
	done   chan struct{}
	stderr bytes.Buffer
}

func startJailedFFmpeg(parent context.Context, cameraID, stream, format string, width, height, threads int, onFrame func([]byte), onFatal func()) (*ffmpegProc, error) {
	ctx, cancel := context.WithCancel(parent)
	args := ffmpegArgs(format, width, height, threads)
	cmd := exec.CommandContext(ctx, "nice", args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	p := &ffmpegProc{
		cmd:    cmd,
		stdin:  stdin,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	cmd.Stderr = &limitedWriter{buf: &p.stderr, max: 2048}

	// Software decode ONLY: empty jail.Files{} (no network, no files, no /dev/dri graphics device).
	if err := jail.Start(cmd, jail.Files{}); err != nil {
		cancel()
		return nil, err
	}

	frameBytes := width * height * 4
	go func() {
		defer close(p.done)
		defer func() {
			cancel()
			waitErr := cmd.Wait()
			if parent.Err() == nil && waitErr != nil {
				if msg := bytes.TrimSpace(p.stderr.Bytes()); len(msg) > 0 {
					slog.Warn("display ffmpeg exited with error", "camera", cameraID, "stream", stream, "error", waitErr, "stderr", string(msg))
				}
			}
		}()
		// Single reusable read buffer: onFrame copies synchronously under DecoderPool's mutex
		// so downstream snapshots are never aliased to this buffer.
		buf := make([]byte, frameBytes)
		for {
			timer := time.AfterFunc(decoderReadTimeout, cancel)
			_, err := io.ReadFull(stdout, buf)
			timer.Stop()
			if err != nil {
				if parent.Err() == nil && onFatal != nil {
					onFatal()
				}
				return
			}
			onFrame(buf)
		}
	}()
	return p, nil
}

func (p *ffmpegProc) close(drain bool) {
	_ = p.stdin.Close()
	if drain {
		select {
		case <-p.done:
			p.cancel()
			return
		case <-time.After(2 * time.Second):
		}
	}
	p.cancel()
	<-p.done
}

type limitedWriter struct {
	buf *bytes.Buffer
	max int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// DecoderTarget describes one desired camera decode slot in grid or single-camera mode.
type DecoderTarget struct {
	CameraID        string
	Width           int
	Height          int
	Single          bool
	HasDistinctMain bool
}

type slotKey struct {
	cameraID string
	width    int
	height   int
	single   bool
}

type runningSlot struct {
	key    slotKey
	cancel context.CancelFunc
	done   chan struct{}
}

type frameSlot struct {
	stream string
	width  int
	height int
	pix    []byte // strictly owned by DecoderPool.mu; never aliased outside
}

// DecoderPool manages active ffmpeg decoders independently of temporary focus/footer overlays.
// Changing focus or showing/hiding the 3 s footer does not change DecoderTargets and never
// restarts any decoder.
type DecoderPool struct {
	factory          DecoderFactory
	onFrame          func(DecodedFrame)
	now              func() time.Time
	mainUpgradeDelay time.Duration

	mu     sync.Mutex
	slots  map[string]*runningSlot
	frames map[string]*frameSlot
}

// NewDecoderPool creates a pool that spawns decoders via factory and reports frames via onFrame.
func NewDecoderPool(factory DecoderFactory, onFrame func(DecodedFrame)) *DecoderPool {
	return &DecoderPool{
		factory:          factory,
		onFrame:          onFrame,
		now:              time.Now,
		mainUpgradeDelay: mainUpgradeDelay,
		slots:            make(map[string]*runningSlot),
		frames:           make(map[string]*frameSlot),
	}
}

// Reconcile converges running decoders to exactly match targets.
// Existing decoders whose (cameraID, width, height, single) key is unchanged stay alive untouched.
func (p *DecoderPool) Reconcile(parent context.Context, targets []DecoderTarget) {
	wanted := make(map[string]DecoderTarget, len(targets))
	for _, t := range targets {
		if t.CameraID != "" && t.Width > 0 && t.Height > 0 {
			wanted[t.CameraID] = t
		}
	}

	var toStop []*runningSlot

	p.mu.Lock()
	for id, slot := range p.slots {
		t, ok := wanted[id]
		if !ok || slot.key != (slotKey{t.CameraID, t.Width, t.Height, t.Single}) {
			toStop = append(toStop, slot)
			delete(p.slots, id)
		}
	}
	// Drop cached frames for cameras that are no longer desired (e.g. offline, removed, or paused).
	for id := range p.frames {
		if _, ok := wanted[id]; !ok {
			delete(p.frames, id)
		}
	}

	for id, t := range wanted {
		if _, exists := p.slots[id]; exists {
			continue
		}
		ctx, cancel := context.WithCancel(parent)
		slot := &runningSlot{
			key:    slotKey{t.CameraID, t.Width, t.Height, t.Single},
			cancel: cancel,
			done:   make(chan struct{}),
		}
		p.slots[id] = slot
		target := t
		go func() {
			defer close(slot.done)
			if target.Single && target.HasDistinctMain {
				p.runSingleWithUpgrade(ctx, target)
			} else {
				_ = p.factory(ctx, target.CameraID, "sub", target.Width, target.Height, p.handleFrame, nil)
			}
		}()
	}
	p.mu.Unlock()

	for _, slot := range toStop {
		slot.cancel()
		<-slot.done
	}
}

// StopAll halts every active decoder and clears cached frames.
func (p *DecoderPool) StopAll() {
	p.mu.Lock()
	toStop := make([]*runningSlot, 0, len(p.slots))
	for id, slot := range p.slots {
		toStop = append(toStop, slot)
		delete(p.slots, id)
	}
	clear(p.frames)
	p.mu.Unlock()

	for _, slot := range toStop {
		slot.cancel()
		<-slot.done
	}
}

// ClearFrame drops any cached frame for cameraID (e.g. when the camera goes offline).
func (p *DecoderPool) ClearFrame(cameraID string) {
	p.mu.Lock()
	delete(p.frames, cameraID)
	p.mu.Unlock()
}

// Frame returns a genuinely immutable copy of the latest decoded frame for cameraID, if any.
func (p *DecoderPool) Frame(cameraID string) (DecodedFrame, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.frames[cameraID]
	if !ok || len(s.pix) == 0 {
		return DecodedFrame{}, false
	}
	cp := make([]byte, len(s.pix))
	copy(cp, s.pix)
	return DecodedFrame{
		CameraID: cameraID,
		Stream:   s.stream,
		Width:    s.width,
		Height:   s.height,
		Pix:      cp,
	}, true
}

// SnapshotFrames returns genuinely immutable, non-aliased copies of all currently decoded frames.
// Subsequent incoming frames can never mutate any slice returned here.
func (p *DecoderPool) SnapshotFrames() map[string]DecodedFrame {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]DecodedFrame, len(p.frames))
	for id, s := range p.frames {
		if len(s.pix) > 0 {
			cp := make([]byte, len(s.pix))
			copy(cp, s.pix)
			out[id] = DecodedFrame{
				CameraID: id,
				Stream:   s.stream,
				Width:    s.width,
				Height:   s.height,
				Pix:      cp,
			}
		}
	}
	return out
}

// CopyFramesInto copies the latest decoded frames into caller-owned reusable buffers in dst
// under DecoderPool's mutex, giving tear-free isolation with zero per-frame allocations.
func (p *DecoderPool) CopyFramesInto(dst map[string]DecodedFrame) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id := range dst {
		if s, ok := p.frames[id]; !ok || len(s.pix) == 0 {
			delete(dst, id)
		}
	}
	for id, s := range p.frames {
		if len(s.pix) == 0 {
			continue
		}
		buf := dst[id].Pix
		if cap(buf) < len(s.pix) {
			buf = make([]byte, len(s.pix))
		} else {
			buf = buf[:len(s.pix)]
		}
		copy(buf, s.pix)
		dst[id] = DecodedFrame{
			CameraID: id,
			Stream:   s.stream,
			Width:    s.width,
			Height:   s.height,
			Pix:      buf,
		}
	}
}

func (p *DecoderPool) handleFrame(f DecodedFrame) {
	p.mu.Lock()
	s := p.frames[f.CameraID]
	if s == nil {
		s = &frameSlot{}
		p.frames[f.CameraID] = s
	}
	if cap(s.pix) < len(f.Pix) {
		s.pix = make([]byte, len(f.Pix))
	} else {
		s.pix = s.pix[:len(f.Pix)]
	}
	copy(s.pix, f.Pix)
	s.stream, s.width, s.height = f.Stream, f.Width, f.Height
	out := DecodedFrame{
		CameraID: f.CameraID,
		Stream:   s.stream,
		Width:    s.width,
		Height:   s.height,
	}
	p.mu.Unlock()
	if p.onFrame != nil {
		p.onFrame(out)
	}
}

// runSingleWithUpgrade shows sub immediately, starts main in parallel after ~2 s,
// swaps cleanly on the first decoded main frame, and falls back to sub if software
// CPU decode drops behind.
func (p *DecoderPool) runSingleWithUpgrade(ctx context.Context, target DecoderTarget) {
	subCtx, cancelSub := context.WithCancel(ctx)
	subDone := make(chan struct{})
	var (
		mu         sync.Mutex
		usingMain  bool
		mainFailed bool
	)

	startSub := func() {
		subCtx, cancelSub = context.WithCancel(ctx)
		subDone = make(chan struct{})
		go func() {
			defer close(subDone)
			_ = p.factory(subCtx, target.CameraID, "sub", target.Width, target.Height, func(f DecodedFrame) {
				mu.Lock()
				ignore := usingMain
				mu.Unlock()
				if !ignore {
					p.handleFrame(f)
				}
			}, nil)
		}()
	}

	startSub()
	defer func() {
		cancelSub()
		<-subDone
	}()

	// Wait ~2 s before starting main in parallel.
	delay := p.mainUpgradeDelay
	if delay <= 0 {
		delay = mainUpgradeDelay
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(delay):
	}

	// Start main decoder in parallel while sub continues rendering.
	mainCtx, cancelMain := context.WithCancel(ctx)
	defer cancelMain()
	mainDone := make(chan struct{})
	mon := NewMainHealthMonitor(p.now())
	var monMu sync.Mutex

	go func() {
		defer close(mainDone)
		_ = p.factory(mainCtx, target.CameraID, "main", target.Width, target.Height, func(f DecodedFrame) {
			mu.Lock()
			if mainFailed {
				mu.Unlock()
				return
			}
			firstMain := !usingMain
			usingMain = true
			mu.Unlock()
			if firstMain {
				// Clean handoff: stop sub once the first main frame has decoded.
				cancelSub()
			}
			p.handleFrame(f)
		}, func(kind DecodeMetricKind, dur time.Duration) {
			monMu.Lock()
			switch kind {
			case MetricInput:
				mon.RecordInput(p.now(), dur)
			case MetricOutput:
				mon.RecordOutput(p.now())
			case MetricReconnect:
				mon.ResetConnection(p.now())
			}
			monMu.Unlock()
		})
	}()

	check := time.NewTicker(500 * time.Millisecond)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			cancelMain()
			<-mainDone
			return
		case <-mainDone:
			// Main stopped unexpectedly while context is still active: ensure sub runs.
			mu.Lock()
			wasUsingMain := usingMain
			usingMain = false
			mainFailed = true
			mu.Unlock()
			if wasUsingMain {
				<-subDone
				startSub()
			}
			<-ctx.Done()
			return
		case <-check.C:
			monMu.Lock()
			fallback, reason := mon.ShouldFallback(p.now())
			monMu.Unlock()
			if fallback {
				slog.Info("falling back to sub-stream for single camera", "camera", target.CameraID, "reason", reason)
				mu.Lock()
				wasUsingMain := usingMain
				usingMain = false
				mainFailed = true
				mu.Unlock()
				cancelMain()
				<-mainDone
				if wasUsingMain {
					<-subDone
					startSub()
				}
				<-ctx.Done()
				return
			}
		}
	}
}
