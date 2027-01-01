package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/direct"
	"github.com/Kron00/jiris/internal/record"
)

func makeTexturedJPEG(t testing.TB, w, h, quality int, box string) []byte {
	t.Helper()
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for y := range h {
		for x := range w {
			off := img.YOffset(x, y)
			img.Y[off] = byte((x*17 + y*31 + (x^y)*7) & 0xff)
		}
	}
	cw, ch := (w+1)/2, (h+1)/2
	for y := range ch {
		for x := range cw {
			off := y*img.CStride + x
			img.Cb[off] = byte(64 + (x*13+y*7)&0x7f)
			img.Cr[off] = byte(64 + (x*5+y*19)&0x7f)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	if box == "" {
		return raw
	}
	text := "jiris-box " + box
	comment := append(binary.BigEndian.AppendUint16([]byte{0xff, 0xfe}, uint16(len(text)+2)), text...)
	return bytes.Join([][]byte{raw[:2], comment, raw[2:]}, nil)
}

func TestDownscaleJPEGAndCache(t *testing.T) {
	full := makeTexturedJPEG(t, 1920, 1080, 90, "0.2500,0.2000,0.3000,0.5000")
	for _, tc := range []struct {
		maxW, wantW, wantH, quality int
	}{
		{960, 960, 540, 82},
		{640, 640, 360, 80},
		{320, 320, 180, 76},
	} {
		out, resized := downscaleJPEG(full, tc.maxW, tc.quality)
		if !resized {
			t.Fatalf("width %d: expected resized", tc.maxW)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("width %d: bad jpeg: %v", tc.maxW, err)
		}
		if cfg.Width != tc.wantW || cfg.Height != tc.wantH {
			t.Errorf("width %d: got %dx%d, want %dx%d", tc.maxW, cfg.Width, cfg.Height, tc.wantW, tc.wantH)
		}
		if len(out) >= len(full)/3 {
			t.Errorf("width %d: not much smaller (%d vs %d)", tc.maxW, len(out), len(full))
		}
	}

	// Does not upscale or fail on invalid bytes.
	small := makeTexturedJPEG(t, 320, 180, 80, "")
	if out, resized := downscaleJPEG(small, 640, 80); resized || !bytes.Equal(out, small) {
		t.Fatalf("small image should stay untouched: resized=%v", resized)
	}
	if out, resized := downscaleJPEG([]byte("not a jpeg"), 320, 80); resized || string(out) != "not a jpeg" {
		t.Fatalf("bad bytes should stay untouched: resized=%v", resized)
	}

	// Non-YCbCr fallback (Gray).
	gray := image.NewGray(image.Rect(0, 0, 640, 360))
	for y := range 360 {
		for x := range 640 {
			gray.SetGray(x, y, color.Gray{Y: byte((x + y) & 0xff)})
		}
	}
	var grayBuf bytes.Buffer
	if err := jpeg.Encode(&grayBuf, gray, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	if out, resized := downscaleJPEG(grayBuf.Bytes(), 320, 76); !resized {
		t.Fatal("expected gray image to resize")
	} else if cfg, err := jpeg.DecodeConfig(bytes.NewReader(out)); err != nil || cfg.Width != 320 || cfg.Height != 180 {
		t.Fatalf("gray resize got %dx%d err=%v", cfg.Width, cfg.Height, err)
	}

	// Cache LRU eviction and invalidation by modTime/size.
	c := thumbCache{limit: 100}
	k1 := thumbKey{id: "a", modNano: 1, size: 100, width: 320}
	k2 := thumbKey{id: "b", modNano: 1, size: 100, width: 320}
	k3 := thumbKey{id: "c", modNano: 1, size: 100, width: 320}
	c.put(k1, make([]byte, 40), "0.1,0.1,0.2,0.2")
	c.put(k2, make([]byte, 40), "0.2,0.2,0.2,0.2")
	if _, box, ok := c.get(k1); !ok || box != "0.1,0.1,0.2,0.2" {
		t.Fatalf("expected k1 hit, got ok=%v box=%q", ok, box)
	}
	c.put(k3, make([]byte, 40), "0.3,0.3,0.2,0.2")
	if _, _, ok := c.get(k2); ok {
		t.Fatal("expected LRU entry k2 to be evicted")
	}
	if _, _, ok := c.get(k1); !ok {
		t.Fatal("expected recently touched k1 to stay")
	}
}

func TestEventThumbnailWidthAndStripWidth(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	cam := b.offline(owner, "Door")
	start := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	ev := b.event(cam, "person", start)

	box1 := "0.1000,0.2000,0.3000,0.4000"
	full := makeTexturedJPEG(t, 1920, 1080, 90, box1)
	picPath := b.server.Watcher.Picture(ev.ID)
	if err := os.WriteFile(picPath, full, 0o600); err != nil {
		t.Fatal(err)
	}
	oldMod := time.Now().Add(-5 * time.Minute)
	os.Chtimes(picPath, oldMod, oldMod)

	fetch := func(path string) (int, http.Header, []byte) {
		r, _ := http.NewRequest("GET", b.url+"/api/v1"+path, nil)
		r.Header.Set("Authorization", "Bearer "+owner)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, body
	}

	// Full original when width omitted.
	status, hdr, origBody := fetch("/events/" + ev.ID + "/thumbnail")
	if status != 200 || len(origBody) != len(full) || hdr.Get("Jiris-Box") != box1 || hdr.Get("Cache-Control") != "private, max-age=604800" {
		t.Fatalf("full: status=%d len=%d/%d box=%q cache=%q", status, len(origBody), len(full), hdr.Get("Jiris-Box"), hdr.Get("Cache-Control"))
	}

	// Downscaled to 640 and 320, preserving Jiris-Box and Cache-Control.
	for _, tc := range []struct {
		query  string
		expect int
	}{
		{"?width=640", 640},
		{"?width=320", 320},
		{"?width=960", 960},
	} {
		st, h, body := fetch("/events/" + ev.ID + "/thumbnail" + tc.query)
		if st != 200 || h.Get("Jiris-Box") != box1 || h.Get("Cache-Control") != "private, max-age=604800" {
			t.Fatalf("%s: status=%d box=%q cache=%q", tc.query, st, h.Get("Jiris-Box"), h.Get("Cache-Control"))
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(body))
		if err != nil || cfg.Width != tc.expect {
			t.Fatalf("%s: decoded %dx%d err=%v, want width %d", tc.query, cfg.Width, cfg.Height, err, tc.expect)
		}
		if len(body) >= len(full)/3 {
			t.Fatalf("%s: expected strong compression (%d vs %d)", tc.query, len(body), len(full))
		}
	}

	// Updating the file on disk invalidates the cached resized thumbnail.
	box2 := "0.5000,0.4000,0.2000,0.3000"
	updated := makeTexturedJPEG(t, 1920, 1080, 88, box2)
	if err := os.WriteFile(picPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	newMod := time.Now().Add(-2 * time.Minute)
	os.Chtimes(picPath, newMod, newMod)
	st, h, _ := fetch("/events/" + ev.ID + "/thumbnail?width=640")
	if st != 200 || h.Get("Jiris-Box") != box2 {
		t.Fatalf("after replace: status=%d box=%q want %q", st, h.Get("Jiris-Box"), box2)
	}

	// Invalid widths rejected.
	for _, bad := range []string{"0", "32", "4000", "abc"} {
		b.want(422, owner, "GET", "/events/"+ev.ID+"/thumbnail?width="+bad, nil, nil)
	}

	// Strip width downscaling.
	seg := record.Segment{
		Path:     "seg.mp4",
		Start:    start,
		End:      start.Add(2 * time.Minute),
		InitSize: 100,
		Size:     1000,
		Parts:    []record.Part{{Offset: 100, Size: 900, Duration: 2 * time.Minute, Key: true}},
	}
	if err := b.db.AddSegment(t.Context(), cam, seg); err != nil {
		t.Fatal(err)
	}
	strip480 := makeTexturedJPEG(t, 480, 270, 85, "")
	for i := range 6 {
		if err := b.server.Strips.Add(cam, start.Add(time.Duration(i*4)*time.Second), strip480); err != nil {
			t.Fatal(err)
		}
	}
	baseStrip := "/cameras/" + cam + "/recording/strip?from=" + start.Format(time.RFC3339) + "&to=" + start.Add(time.Minute).Format(time.RFC3339) + "&every=4"
	fullStrip := b.follow(owner, baseStrip, func([]entry) bool { return false })
	smallStrip := b.follow(owner, baseStrip+"&width=240", func([]entry) bool { return false })
	if len(fullStrip) != 6 || len(smallStrip) != 6 {
		t.Fatalf("strip counts full=%d small=%d", len(fullStrip), len(smallStrip))
	}
	for i := range smallStrip {
		if smallStrip[i].kind != direct.Small {
			t.Fatalf("wrong kind %d", smallStrip[i].kind)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(smallStrip[i].data))
		if err != nil || cfg.Width != 240 || cfg.Height != 135 {
			t.Fatalf("strip[%d] got %dx%d err=%v", i, cfg.Width, cfg.Height, err)
		}
		if len(smallStrip[i].data) >= len(fullStrip[i].data)/2 {
			t.Fatalf("strip[%d] not smaller: %d vs %d", i, len(smallStrip[i].data), len(fullStrip[i].data))
		}
	}
	for _, bad := range []string{"0", "32", "500", "abc"} {
		b.want(422, owner, "GET", baseStrip+"&width="+bad, nil, nil)
	}
}

func TestResizeLimiterBoundsConcurrencyAndRespectsContext(t *testing.T) {
	limiter := resizeLimiter{max: 2}
	var current, peak atomic.Int32
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := limiter.acquire(t.Context()); err != nil {
				t.Errorf("acquire failed: %v", err)
				return
			}
			n := current.Add(1)
			for {
				old := peak.Load()
				if n <= old || peak.CompareAndSwap(old, n) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			current.Add(-1)
			limiter.release()
		}()
	}
	wg.Wait()
	if got := peak.Load(); got > 2 || got == 0 {
		t.Fatalf("peak concurrency = %d, want 1..2", got)
	}

	// Hold both slots and verify a cancelled context fails immediately without leaking slots.
	if err := limiter.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := limiter.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := limiter.acquire(ctx); err == nil {
		t.Fatal("expected timeout error while limiter is full")
	}
	limiter.release()
	limiter.release()
	// Both slots are usable again.
	if err := limiter.acquire(t.Context()); err != nil {
		t.Fatalf("slot leaked after timeout: %v", err)
	}
	limiter.release()
}

func TestThumbCacheSingleflightAndCacheHit(t *testing.T) {
	cache := thumbCache{limit: 1 << 20}
	limiter := resizeLimiter{max: 2}
	key := thumbKey{id: "ev1", modNano: 100, size: 500, width: 640}
	var loads atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	want := []byte{0xff, 0xd8, 0x01, 0x02, 0xff, 0xd9}

	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, box, err := cache.getOrLoad(t.Context(), key, &limiter, func(context.Context) ([]byte, string, error) {
				if loads.Add(1) == 1 {
					close(started)
				}
				<-release
				return want, "0.1,0.2,0.3,0.4", nil
			})
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(data, want) || box != "0.1,0.2,0.3,0.4" {
				errs <- io.ErrUnexpectedEOF
			}
		}()
	}
	<-started
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("singleflight caller failed: %v", err)
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("load ran %d times for %d concurrent misses, want 1", got, n)
	}

	// Subsequent call hits cache without running load or taking a resize slot.
	if err := limiter.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := limiter.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		limiter.release()
		limiter.release()
	}()
	data, box, err := cache.getOrLoad(t.Context(), key, &limiter, func(context.Context) ([]byte, string, error) {
		loads.Add(1)
		return nil, "", io.EOF
	})
	if err != nil || !bytes.Equal(data, want) || box != "0.1,0.2,0.3,0.4" {
		t.Fatalf("cache hit failed: err=%v len=%d box=%q", err, len(data), box)
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("cache hit invoked load: count=%d", got)
	}

	// Leader cancellation must not break a waiting follower.
	key2 := thumbKey{id: "ev2", modNano: 100, size: 500, width: 640}
	limiter2 := resizeLimiter{max: 2}
	started2 := make(chan struct{})
	release2 := make(chan struct{})
	leaderCtx, leaderCancel := context.WithCancel(t.Context())
	leaderDone := make(chan error, 1)
	go func() {
		_, _, err := cache.getOrLoad(leaderCtx, key2, &limiter2, func(ctx context.Context) ([]byte, string, error) {
			close(started2)
			select {
			case <-release2:
				return want, "0.2,0.2,0.3,0.3", nil
			case <-ctx.Done():
				return nil, "", ctx.Err()
			}
		})
		leaderDone <- err
	}()
	<-started2
	followerDone := make(chan error, 1)
	go func() {
		data, box, err := cache.getOrLoad(t.Context(), key2, &limiter2, func(context.Context) ([]byte, string, error) {
			return nil, "", io.EOF
		})
		if err != nil {
			followerDone <- err
			return
		}
		if !bytes.Equal(data, want) || box != "0.2,0.2,0.3,0.3" {
			followerDone <- io.ErrUnexpectedEOF
			return
		}
		followerDone <- nil
	}()
	time.Sleep(20 * time.Millisecond)
	leaderCancel()
	if err := <-leaderDone; err == nil {
		t.Fatal("expected cancelled leader error")
	}
	close(release2)
	if err := <-followerDone; err != nil {
		t.Fatalf("follower failed after leader cancelled: %v", err)
	}
}

func TestThumbCachePanicRecoveryAndLastWaiterCleanup(t *testing.T) {
	cache := thumbCache{limit: 1 << 20}
	limiter := resizeLimiter{max: 1}

	// 1. A panic inside load is recovered as an error and releases the limiter slot.
	kPanic := thumbKey{id: "panic", modNano: 1, size: 10, width: 320}
	if _, _, err := cache.getOrLoad(t.Context(), kPanic, &limiter, func(context.Context) ([]byte, string, error) {
		panic("boom")
	}); err == nil {
		t.Fatal("expected error from recovered panic")
	}
	// Limiter slot was released and inflight cleaned up; next call succeeds.
	want := []byte{0xff, 0xd8, 0x05, 0xff, 0xd9}
	if data, _, err := cache.getOrLoad(t.Context(), kPanic, &limiter, func(context.Context) ([]byte, string, error) {
		return want, "", nil
	}); err != nil || !bytes.Equal(data, want) {
		t.Fatalf("post-panic load failed: err=%v len=%d", err, len(data))
	}

	// 2. When the only waiter cancels, inflight is removed immediately so a fresh caller
	// does not inherit context.Canceled.
	kCancel := thumbKey{id: "cancel", modNano: 2, size: 10, width: 320}
	limiter2 := resizeLimiter{max: 2}
	started := make(chan struct{})
	unblockOld := make(chan struct{})
	ctx1, cancel1 := context.WithCancel(t.Context())
	done1 := make(chan error, 1)
	go func() {
		_, _, err := cache.getOrLoad(ctx1, kCancel, &limiter2, func(ctx context.Context) ([]byte, string, error) {
			close(started)
			<-unblockOld
			return nil, "", ctx.Err()
		})
		done1 <- err
	}()
	<-started
	cancel1()
	if err := <-done1; err == nil {
		t.Fatal("expected cancellation error for first caller")
	}
	// Immediately start a new caller while the cancelled goroutine has not yet exited.
	data, box, err := cache.getOrLoad(t.Context(), kCancel, &limiter2, func(context.Context) ([]byte, string, error) {
		return want, "0.1,0.1,0.2,0.2", nil
	})
	close(unblockOld)
	if err != nil || !bytes.Equal(data, want) || box != "0.1,0.1,0.2,0.2" {
		t.Fatalf("second caller after last-waiter cancel failed: err=%v box=%q", err, box)
	}
}

func BenchmarkDownscale(b *testing.B) {
	ev1920 := makeTexturedJPEG(b, 1920, 1080, 90, "0.1,0.1,0.2,0.2")
	st480 := makeTexturedJPEG(b, 480, 270, 82, "")
	b.Run("Event1920To640", func(b *testing.B) {
		for range b.N {
			downscaleJPEG(ev1920, 640, 80)
		}
	})
	b.Run("Event1920To320", func(b *testing.B) {
		for range b.N {
			downscaleJPEG(ev1920, 320, 76)
		}
	})
	b.Run("Strip480To240", func(b *testing.B) {
		for range b.N {
			downscaleJPEG(st480, 240, 68)
		}
	})
}
