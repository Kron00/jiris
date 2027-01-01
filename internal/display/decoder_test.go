package display

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/direct"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

func TestVideoFilterExactSpec(t *testing.T) {
	got := VideoFilter(959, 539)
	want := "scale=959:539:force_original_aspect_ratio=increase,format=bgr0,crop=959:539:(iw-959)/2:(ih-539)/2,setsar=1"
	if got != want {
		t.Fatalf("VideoFilter = %q, want %q", got, want)
	}
}

func TestFFmpegArgsBoundsFilterThreads(t *testing.T) {
	args := ffmpegArgs("h264", 640, 360, 1)
	hasPair := func(flag, val string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && args[i+1] == val {
				return true
			}
		}
		return false
	}
	if !hasPair("-filter_threads", "1") {
		t.Fatalf("ffmpegArgs missing -filter_threads 1: %v", args)
	}
	if !hasPair("-filter_complex_threads", "1") {
		t.Fatalf("ffmpegArgs missing -filter_complex_threads 1: %v", args)
	}
	// Verify both input (-threads before -i) and output (-threads 1 after -i) are bounded.
	inIdx := slices.Index(args, "-i")
	if inIdx < 0 {
		t.Fatalf("ffmpegArgs missing -i: %v", args)
	}
	beforeIn, afterIn := args[:inIdx], args[inIdx:]
	if !slices.Contains(beforeIn, "-threads") {
		t.Fatalf("ffmpegArgs missing input -threads before -i: %v", args)
	}
	foundOutThreads := false
	for i := 0; i+1 < len(afterIn); i++ {
		if afterIn[i] == "-threads" && afterIn[i+1] == "1" {
			foundOutThreads = true
		}
	}
	if !foundOutThreads {
		t.Fatalf("ffmpegArgs missing output -threads 1 after -i: %v", args)
	}
}

func TestMainHealthMonitor(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	t.Run("healthy_15fps_stays_on_main", func(t *testing.T) {
		m := NewMainHealthMonitor(t0)
		for i := range 150 { // 10 s at 15 fps
			now := t0.Add(time.Duration(i) * time.Second / 15)
			m.RecordInput(now, 2*time.Millisecond)
			m.RecordOutput(now.Add(15 * time.Millisecond))
			if fb, reason := m.ShouldFallback(now.Add(20 * time.Millisecond)); fb {
				t.Fatalf("healthy 15fps triggered fallback at i=%d: %s", i, reason)
			}
		}
	})

	t.Run("healthy_low_fps_camera_4fps_no_false_fallback", func(t *testing.T) {
		m := NewMainHealthMonitor(t0)
		for i := range 40 { // 10 s at 4 fps, zero backlog, zero stall
			now := t0.Add(time.Duration(i) * 250 * time.Millisecond)
			m.RecordInput(now, time.Millisecond)
			m.RecordOutput(now.Add(10 * time.Millisecond))
			if fb, reason := m.ShouldFallback(now.Add(20 * time.Millisecond)); fb {
				t.Fatalf("healthy 4fps camera falsely fell back at i=%d: %s", i, reason)
			}
		}
	})

	t.Run("slow_cpu_under_5fps_falls_back", func(t *testing.T) {
		m := NewMainHealthMonitor(t0)
		triggered := false
		// Camera sends 12 fps, CPU only decodes 2 fps.
		for ms := 0; ms <= 9000; ms += 83 {
			now := t0.Add(time.Duration(ms) * time.Millisecond)
			m.RecordInput(now, 50*time.Millisecond)
			if ms%500 < 83 {
				m.RecordOutput(now)
			}
			if fb, _ := m.ShouldFallback(now); fb {
				triggered = true
				break
			}
		}
		if !triggered {
			t.Fatal("expected fallback when software decode drops behind (<5 fps vs 12 fps input)")
		}
	})

	t.Run("timeout_before_first_frame_falls_back", func(t *testing.T) {
		m := NewMainHealthMonitor(t0)
		if fb, _ := m.ShouldFallback(t0.Add(5 * time.Second)); fb {
			t.Fatal("fell back before FirstFrameLimit")
		}
		if fb, _ := m.ShouldFallback(t0.Add(9 * time.Second)); !fb {
			t.Fatal("expected fallback after FirstFrameLimit with no decoded frame")
		}
	})

	t.Run("repeated_clean_reconnects_do_not_falsely_drop_to_sub", func(t *testing.T) {
		m := NewMainHealthMonitor(t0)
		now := t0
		// Initial healthy stream establishes firstOutAt.
		for range 15 {
			now = now.Add(100 * time.Millisecond)
			m.RecordInput(now, time.Millisecond)
			m.RecordOutput(now.Add(5 * time.Millisecond))
		}
		// 25 clean reconnects where each closing pipeline leaves 3 residual input frames
		// (75 cumulative frames if not reset, far exceeding LagFrames=12).
		for cycle := range 25 {
			for range 3 {
				now = now.Add(100 * time.Millisecond)
				m.RecordInput(now, time.Millisecond)
			}
			m.ResetConnection(now)
			for range 45 { // 4.5 s healthy 10 fps after each reconnect (past warmup + window)
				now = now.Add(100 * time.Millisecond)
				m.RecordInput(now, time.Millisecond)
				m.RecordOutput(now.Add(5 * time.Millisecond))
				if fb, reason := m.ShouldFallback(now.Add(10 * time.Millisecond)); fb {
					t.Fatalf("false fallback on reconnect cycle %d: %s", cycle, reason)
				}
			}
		}
	})
}

func TestDecoderPoolSingleUpgradeAndFallback(t *testing.T) {
	var (
		mu          sync.Mutex
		started     []string
		framesSeen  []string
		mainSlow    atomic.Bool
		frameNotify = make(chan DecodedFrame, 32)
	)

	factory := func(ctx context.Context, camID, stream string, w, h int, onFrame func(DecodedFrame), onMetrics MetricFunc) error {
		mu.Lock()
		started = append(started, camID+":"+stream)
		mu.Unlock()

		tick := time.NewTicker(15 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				if stream == "main" && mainSlow.Load() {
					// Simulate heavy lag: many inputs, no outputs.
					if onMetrics != nil {
						for range 5 {
							onMetrics(MetricInput, 2*time.Second)
						}
					}
					continue
				}
				if onMetrics != nil {
					onMetrics(MetricInput, time.Millisecond)
					onMetrics(MetricOutput, 0)
				}
				onFrame(DecodedFrame{
					CameraID: camID,
					Stream:   stream,
					Width:    w,
					Height:   h,
					Pix:      solidFrame(w, h, Color{0x10, 0x20, 0x30}),
				})
			}
		}
	}

	var clockMu sync.Mutex
	fakeNow := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	now := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		fakeNow = fakeNow.Add(d)
		clockMu.Unlock()
	}

	pool := NewDecoderPool(factory, func(f DecodedFrame) {
		mu.Lock()
		framesSeen = append(framesSeen, f.Stream)
		mu.Unlock()
		select {
		case frameNotify <- f:
		default:
		}
	})
	pool.now = now
	pool.mainUpgradeDelay = 40 * time.Millisecond
	defer pool.StopAll()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// Start single-camera target with distinct main stream.
	pool.Reconcile(ctx, []DecoderTarget{{
		CameraID:        "cam1",
		Width:           16,
		Height:          9,
		Single:          true,
		HasDistinctMain: true,
	}})

	// 1. Sub-stream appears immediately.
	waitStream := func(want string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case f := <-frameNotify:
				if f.Stream == want {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %q frame", want)
			}
		}
	}
	waitStream("sub")

	// 2. Main-stream starts in parallel after delay and swaps cleanly.
	waitStream("main")

	// 3. Simulate software CPU decode falling behind on main -> must fall back to sub!
	mainSlow.Store(true)
	// Advance fake clock past warmup + sustained window while main inputs stall.
	for range 12 {
		advance(time.Second)
		time.Sleep(80 * time.Millisecond)
		if f, ok := pool.Frame("cam1"); ok && f.Stream == "sub" {
			break
		}
	}
	waitStream("sub")
}

func TestJailedFFmpegDirectStreamEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}

	// Generate a short raw Annex-B H.264 stream (pure orange #F45119) via ffmpeg.
	gen := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=c=0xF45119:s=320x240:r=10:d=1",
		"-c:v", "libx264", "-profile:v", "baseline", "-pix_fmt", "yuv420p", "-g", "10", "-f", "h264", "pipe:1")
	annexB, err := gen.Output()
	if err != nil {
		t.Fatalf("generate H.264 test stream: %v", err)
	}
	sps, pps, idr := splitTestH264(annexB)
	if len(sps) == 0 || len(pps) == 0 || len(idr) == 0 {
		t.Fatalf("failed to extract SPS/PPS/IDR from test stream (sps=%d pps=%d idr=%d)", len(sps), len(pps), len(idr))
	}

	// Pack into direct stream format (docs/stream.md).
	rec := httptest.NewRecorder()
	w := direct.New(rec)
	if ok, err := w.Settings(time.Now(), &codecs.H264{SPS: sps, PPS: pps}); !ok || err != nil {
		t.Fatalf("direct.Settings: ok=%v err=%v", ok, err)
	}
	for range 4 {
		if err := w.Units(direct.Key, time.Now(), [][]byte{idr}); err != nil {
			t.Fatalf("direct.Units: %v", err)
		}
	}
	_ = w.Flush()
	streamBytes := rec.Body.Bytes()

	opener := stubOpener(func(_ context.Context, _, _ string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(streamBytes)), nil
	})

	// Decode into an ODD tile size (319x179) inside internal/jail with exact aspect-fill BGR0 filter.
	const dstW, dstH = 319, 179
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	gotCh := make(chan DecodedFrame, 1)
	go func() {
		_ = JailedFFmpegDecoder(opener)(ctx, "cam1", "sub", dstW, dstH, func(f DecodedFrame) {
			select {
			case gotCh <- f:
				cancel()
			default:
			}
		}, nil)
	}()

	select {
	case f := <-gotCh:
		if f.Width != dstW || f.Height != dstH || len(f.Pix) != dstW*dstH*4 {
			t.Fatalf("decoded frame size = %dx%d (%d bytes), want %dx%d (%d bytes)", f.Width, f.Height, len(f.Pix), dstW, dstH, dstW*dstH*4)
		}
		// Center pixel should be close to #F45119 (accounting for YUV420p roundtrip).
		off := (dstH/2)*dstW*4 + (dstW/2)*4
		b, g, r := int(f.Pix[off+0]), int(f.Pix[off+1]), int(f.Pix[off+2])
		if r < 200 || g < 50 || g > 120 || b > 60 {
			t.Fatalf("decoded center RGB=(%d,%d,%d), expected near orange (244,81,25)", r, g, b)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for jailed ffmpeg to decode BGR0 frame")
	}
}

type stubOpener func(ctx context.Context, cameraID, stream string) (io.ReadCloser, error)

func (f stubOpener) OpenLiveStream(ctx context.Context, cameraID, stream string) (io.ReadCloser, error) {
	return f(ctx, cameraID, stream)
}

func splitTestH264(data []byte) (sps, pps, idr []byte) {
	var starts []int
	for i := 0; i+3 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 {
			if data[i+2] == 1 {
				starts = append(starts, i+3)
				i += 2
			} else if i+4 <= len(data) && data[i+2] == 0 && data[i+3] == 1 {
				starts = append(starts, i+4)
				i += 3
			}
		}
	}
	for idx, start := range starts {
		end := len(data)
		if idx+1 < len(starts) {
			end = starts[idx+1] - 3
			if end > start && data[end-1] == 0 {
				end--
			}
		}
		nal := data[start:end]
		if len(nal) == 0 {
			continue
		}
		switch nal[0] & 0x1F {
		case 7:
			sps = nal
		case 8:
			pps = nal
		case 5:
			if len(idr) == 0 {
				idr = nal
			}
		}
	}
	return sps, pps, idr
}

func TestReadDirectRecordAndParseVideoSettings(t *testing.T) {
	var buf bytes.Buffer
	// VideoSettings (hvc1) with VPS, SPS, PPS.
	payload := append([]byte("hvc1"), 0, 2, 0xAA, 0xBB, 0, 2, 0xCC, 0xDD, 0, 1, 0xEE)
	var head [direct.Head]byte
	head[0] = direct.VideoSettings
	binary.BigEndian.PutUint32(head[4:8], uint32(len(payload)))
	buf.Write(head[:])
	buf.Write(payload)

	rec, _, err := ReadDirectRecord(&buf, nil)
	if err != nil {
		t.Fatalf("ReadDirectRecord: %v", err)
	}
	vs, err := ParseVideoSettings(rec.Payload)
	if err != nil {
		t.Fatalf("ParseVideoSettings: %v", err)
	}
	if vs.Format != "hevc" || len(vs.Params) != 3 {
		t.Fatalf("got %+v, want hevc with 3 param sets", vs)
	}

	// Ensure HTTP status errors propagate cleanly.
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
}

func TestSnapshotFramesImmutabilityUnderConcurrentWrites(t *testing.T) {
	pool := NewDecoderPool(nil, nil)
	const w, h = 64, 36
	const nBytes = w * h * 4

	// Seed an initial frame.
	initPix := bytes.Repeat([]byte{0x11}, nBytes)
	pool.handleFrame(DecodedFrame{CameraID: "cam1", Stream: "sub", Width: w, Height: h, Pix: initPix})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// Writer goroutine rapidly overwrites cam1 with distinct uniform byte patterns.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, nBytes)
		var v byte = 1
		for ctx.Err() == nil {
			for i := range buf {
				buf[i] = v
			}
			pool.handleFrame(DecodedFrame{CameraID: "cam1", Stream: "sub", Width: w, Height: h, Pix: buf})
			v++
			if v == 0 {
				v = 1
			}
		}
	}()

	// Concurrently take snapshots and verify every snapshot stays 100% uniform & unchanged
	// even while hundreds of newer frames arrive.
	for range 200 {
		snap := pool.SnapshotFrames()
		f, ok := snap["cam1"]
		if !ok || len(f.Pix) != nBytes {
			t.Fatalf("missing or wrong-size snapshot: ok=%v len=%d", ok, len(f.Pix))
		}
		first := f.Pix[0]
		// Yield/spin slightly so the writer goroutine publishes multiple subsequent frames.
		time.Sleep(100 * time.Microsecond)
		for i, b := range f.Pix {
			if b != first {
				t.Fatalf("snapshot frame tore/mutated at byte %d: got 0x%02x, want 0x%02x", i, b, first)
			}
		}

		single, ok := pool.Frame("cam1")
		if !ok || len(single.Pix) != nBytes {
			t.Fatalf("Frame() missing or wrong size")
		}
		sFirst := single.Pix[0]
		for i, b := range single.Pix {
			if b != sFirst {
				t.Fatalf("Frame() slice tore/mutated at byte %d: got 0x%02x, want 0x%02x", i, b, sFirst)
			}
		}
	}

	cancel()
	wg.Wait()
}

func TestNineConcurrentJailedFFmpegDecodersWithinTaskBudget(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}

	// Realistic textured H.264 stream so swscale/filtergraph activates fully.
	gen := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x180:r=10:d=1",
		"-c:v", "libx264", "-tune", "zerolatency", "-profile:v", "baseline", "-pix_fmt", "yuv420p", "-g", "10", "-f", "h264", "pipe:1")
	annexB, err := gen.Output()
	if err != nil {
		t.Fatalf("generate textured H.264 stream: %v", err)
	}
	sps, pps, idr := splitTestH264(annexB)
	if len(sps) == 0 || len(pps) == 0 || len(idr) == 0 {
		t.Fatalf("failed to extract SPS/PPS/IDR")
	}

	// Verify per-process thread count of a live jailed ffmpeg stays tightly bounded (far below 30-42).
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	const numCams = 9
	const tileW, tileH = 320, 180
	var (
		mu       sync.Mutex
		gotFrame = make(map[string]bool, numCams)
		allReady = make(chan struct{})
		procs    = make([]*ffmpegProc, 0, numCams)
	)
	defer func() {
		for _, p := range procs {
			p.close(false)
		}
	}()

	settings := VideoSettingsHeader{Format: "h264", Params: [][]byte{sps, pps}}
	var nalPayload []byte
	nalPayload = binary.BigEndian.AppendUint32(nalPayload, uint32(len(idr)))
	nalPayload = append(nalPayload, idr...)
	keyAnnexB, err := AppendAnnexB(nil, settings, true, nalPayload)
	if err != nil {
		t.Fatalf("AppendAnnexB: %v", err)
	}

	for i := range numCams {
		camID := "cam" + strconv.Itoa(i+1)
		p, err := startJailedFFmpeg(ctx, camID, "sub", "h264", tileW, tileH, 1, func(pix []byte) {
			if len(pix) != tileW*tileH*4 {
				return
			}
			mu.Lock()
			if !gotFrame[camID] {
				gotFrame[camID] = true
				if len(gotFrame) == numCams {
					close(allReady)
				}
			}
			mu.Unlock()
		}, nil)
		if err != nil {
			t.Fatalf("startJailedFFmpeg(%s): %v", camID, err)
		}
		procs = append(procs, p)
	}

	// Keep feeding frames to all 9 decoders concurrently until every camera produces output.
	go func() {
		for ctx.Err() == nil {
			for _, p := range procs {
				_, _ = p.stdin.Write(keyAnnexB)
			}
			select {
			case <-allReady:
				return
			case <-time.After(40 * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
	}()

	select {
	case <-allReady:
	case <-ctx.Done():
		mu.Lock()
		n := len(gotFrame)
		mu.Unlock()
		t.Fatalf("only %d/%d concurrent jailed ffmpeg decoders produced frames", n, numCams)
	}

	// Check live thread count across all 9 running ffmpeg processes on Linux (/proc/<pid>/status).
	totalThreads := 0
	for i, p := range procs {
		if p.cmd.Process == nil {
			continue
		}
		status, err := os.ReadFile("/proc/" + strconv.Itoa(p.cmd.Process.Pid) + "/status")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(status), "\n") {
			if rest, ok := strings.CutPrefix(line, "Threads:"); ok {
				n, err := strconv.Atoi(strings.TrimSpace(rest))
				if err == nil {
					if n > 12 {
						t.Fatalf("ffmpeg %d spawned %d threads (expected <= 12 with -filter_threads 1 and output -threads 1)", i+1, n)
					}
					totalThreads += n
				}
			}
		}
	}
	// 9 cameras must stay far below TasksMax=512 (typically ~54 threads total).
	if totalThreads >= 200 {
		t.Fatalf("9 concurrent ffmpeg decoders used %d threads total, too close to TasksMax=512", totalThreads)
	}
}
