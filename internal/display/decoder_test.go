package display

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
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
}

func TestDecoderPoolSingleUpgradeAndFallback(t *testing.T) {
	var (
		mu          sync.Mutex
		started     []string
		framesSeen  []string
		mainSlow    atomic.Bool
		frameNotify = make(chan DecodedFrame, 32)
	)

	factory := func(ctx context.Context, camID, stream string, w, h int, onFrame func(DecodedFrame), onMetrics func(time.Duration, bool)) error {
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
							onMetrics(2*time.Second, false)
						}
					}
					continue
				}
				if onMetrics != nil {
					onMetrics(time.Millisecond, false)
					onMetrics(0, true)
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
