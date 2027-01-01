package display

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeFB struct {
	mu          sync.Mutex
	info        FBInfo
	flushes     int
	clears      int
	blanked     bool
	blankCalls  []bool
	changed     bool
	closed      bool
	lastCanvas  []byte
	flushActive []string
	activeVT    func() string
}

func newFakeFB(w, h int, activeVT func() string) *fakeFB {
	return &fakeFB{
		info: FBInfo{
			Width:      w,
			Height:     h,
			LineLength: w * 4,
			SmemLen:    w * h * 4,
			Format:     StandardBGR0,
		},
		activeVT: activeVT,
	}
}

func (f *fakeFB) Info() FBInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info
}

func (f *fakeFB) Flush(canvas *Canvas) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flushes++
	if f.activeVT != nil {
		f.flushActive = append(f.flushActive, f.activeVT())
	}
	f.lastCanvas = append(f.lastCanvas[:0], canvas.Pix...)
	return nil
}

func (f *fakeFB) ClearBlack() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clears++
	return nil
}

func (f *fakeFB) Blank(powerdown bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blanked = powerdown
	f.blankCalls = append(f.blankCalls, powerdown)
	return nil
}

func (f *fakeFB) CheckChanged() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.changed
	f.changed = false
	return c, nil
}

func (f *fakeFB) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

type fakeHW struct {
	mu         sync.Mutex
	activeVT   string
	switches   []int
	connected  bool
	kernelWarn bool
	tty1Stat   TTYStat
	noFB       bool
	fbW, fbH   int
	openCount  int
	fb         *fakeFB
	notifies   []string
	restored   bool
}

func newFakeHW() *fakeHW {
	return &fakeHW{
		activeVT:  "tty1",
		connected: true,
		fbW:       1280,
		fbH:       720,
		tty1Stat:  TTYStat{UID: 0, Atime: time.Date(2027, 1, 1, 11, 0, 0, 0, time.UTC)},
	}
}

func (h *fakeHW) OpenFB() (Framebuffer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.openCount++
	if h.noFB {
		return nil, ErrNoFramebuffer
	}
	h.fb = newFakeFB(h.fbW, h.fbH, h.ActiveVT)
	return h.fb, nil
}

func (h *fakeHW) ActiveVT() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.activeVT
}

func (h *fakeHW) SwitchVT(num int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.switches = append(h.switches, num)
	h.activeVT = fmt.Sprintf("tty%d", num)
	return nil
}

func (h *fakeHW) PrepareWallVT()                                  {}
func (h *fakeHW) RestoreVT()                                      { h.mu.Lock(); h.restored = true; h.mu.Unlock() }
func (h *fakeHW) StartKeyReader(context.Context, chan<- KeyEvent) error { return nil }
func (h *fakeHW) StatTTY1() (TTYStat, error)                      { h.mu.Lock(); defer h.mu.Unlock(); return h.tty1Stat, nil }
func (h *fakeHW) DisplayConnected() bool                          { h.mu.Lock(); defer h.mu.Unlock(); return h.connected }
func (h *fakeHW) KernelWarning() bool                             { h.mu.Lock(); defer h.mu.Unlock(); return h.kernelWarn }
func (h *fakeHW) Notify(s string)                                 { h.mu.Lock(); h.notifies = append(h.notifies, s); h.mu.Unlock() }
func (h *fakeHW) WatchdogInterval() time.Duration                 { return 0 }
func (h *fakeHW) Close() error                                    { return nil }

func TestParseKeys(t *testing.T) {
	byteCh := make(chan byte, 64)
	out := make(chan KeyEvent, 32)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go ParseKeys(ctx, byteCh, out, 15*time.Millisecond)

	send := func(b ...byte) {
		for _, x := range b {
			byteCh <- x
		}
	}
	expect := func(want KeyEvent) {
		t.Helper()
		select {
		case got := <-out:
			if got != want {
				t.Fatalf("key = %+v, want %+v", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for %+v", want)
		}
	}

	send('1', '9', '0', 'g', 'G', '\r', 'l', 'L')
	expect(KeyEvent{Kind: KeyDigit, Digit: 1})
	expect(KeyEvent{Kind: KeyDigit, Digit: 9})
	expect(KeyEvent{Kind: KeyGrid})
	expect(KeyEvent{Kind: KeyGrid})
	expect(KeyEvent{Kind: KeyGrid})
	expect(KeyEvent{Kind: KeyEnter})
	expect(KeyEvent{Kind: KeyLogin})
	expect(KeyEvent{Kind: KeyLogin})

	// CSI and SS3 left/right arrows.
	send(0x1b, '[', 'C', 0x1b, '[', 'D', 0x1b, 'O', 'C', 0x1b, 'O', 'D')
	expect(KeyEvent{Kind: KeyRight})
	expect(KeyEvent{Kind: KeyLeft})
	expect(KeyEvent{Kind: KeyRight})
	expect(KeyEvent{Kind: KeyLeft})

	// Bare Esc (no follow-up byte within timeout).
	send(0x1b)
	expect(KeyEvent{Kind: KeyEscape})

	// Unrecognized key still produces KeyOther (wakes display).
	send(' ')
	expect(KeyEvent{Kind: KeyOther})
}

func TestDisplayConnectedAndLidProbe(t *testing.T) {
	if EvaluateDisplayConnected([]ConnectorStatus{{Name: "card0-HDMI-A-1", Connected: false}}, false, true) {
		t.Fatal("disconnected HDMI should not be connected")
	}
	if !EvaluateDisplayConnected([]ConnectorStatus{{Name: "card0-HDMI-A-1", Connected: true}}, false, true) {
		t.Fatal("connected HDMI should be connected")
	}
	// Laptop lid closed with only internal panel -> NOT connected.
	if EvaluateDisplayConnected([]ConnectorStatus{{Name: "card0-eDP-1", Connected: true}}, true, true) {
		t.Fatal("closed lid with only internal eDP panel must stay off")
	}
	// Laptop lid closed WITH external monitor -> connected.
	if !EvaluateDisplayConnected([]ConnectorStatus{
		{Name: "card0-eDP-1", Connected: true},
		{Name: "card0-HDMI-A-1", Connected: true},
	}, true, true) {
		t.Fatal("closed lid with external HDMI monitor must stay connected")
	}

	// Probe real fake sysfs/procfs tree.
	root := t.TempDir()
	hdmi := filepath.Join(root, "sys/class/drm/card0-HDMI-A-1")
	edp := filepath.Join(root, "sys/class/drm/card0-eDP-1")
	lid := filepath.Join(root, "proc/acpi/button/lid/LID0")
	for _, d := range []string{hdmi, edp, lid} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(edp, "status"), []byte("connected\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hdmi, "status"), []byte("disconnected\n"), 0o644)
	_ = os.WriteFile(filepath.Join(lid, "state"), []byte("state:      closed\n"), 0o644)
	fbPath := filepath.Join(root, "fb0")
	_ = os.WriteFile(fbPath, nil, 0o644)

	if ProbeDisplayConnected(root, fbPath) {
		t.Fatal("expected false when lid is closed and only eDP-1 is connected")
	}
	_ = os.WriteFile(filepath.Join(hdmi, "status"), []byte("connected\n"), 0o644)
	if !ProbeDisplayConnected(root, fbPath) {
		t.Fatal("expected true when lid is closed and HDMI-A-1 is connected")
	}
}

func TestClientEventsBeforeStateAndReconnectReload(t *testing.T) {
	dir, err := os.MkdirTemp("", "jiris-disp-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "display.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var (
		mu       sync.Mutex
		order    []string
		connNum  int
		dropFirst = make(chan struct{})
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/display/events", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		connNum++
		n := connNum
		order = append(order, fmt.Sprintf("events#%d", n))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": hello\n\n")
		w.(http.Flusher).Flush()
		if n == 1 {
			<-dropFirst // force first connection drop to test reconnect ordering
			return
		}
		// Send a wake event for a camera NOT in the current camera list.
		fmt.Fprint(w, "event: wake\ndata: {\"camera_id\":\"deleted-cam\",\"label\":\"person\",\"at\":\"2027-01-01T12:00:05Z\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/api/v1/display/state", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := connNum
		order = append(order, fmt.Sprintf("state#%d", n))
		mu.Unlock()
		mode := "wake"
		if n >= 2 {
			mode = "always"
		}
		_ = json.NewEncoder(w).Encode(DisplayState{
			Mode:       mode,
			SetupReady: true,
			Cameras:    []CameraInfo{{ID: "cam1", Name: "Front", Online: true}},
		})
	})

	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := NewClient(sock)
	out := make(chan ServerEvent, 16)
	go client.Subscribe(ctx, out)

	// Receive first state snapshot.
	ev1 := <-out
	if ev1.State == nil || ev1.State.Mode != "wake" {
		t.Fatalf("first event = %+v, want state mode=wake", ev1)
	}
	// Drop first SSE stream to trigger reconnect.
	close(dropFirst)

	// Receive reloaded state snapshot after reconnect, then wake event.
	ev2 := <-out
	if ev2.State == nil || ev2.State.Mode != "always" {
		t.Fatalf("second event = %+v, want reloaded state mode=always", ev2)
	}
	ev3 := <-out
	if ev3.Wake == nil || ev3.Wake.CameraID != "deleted-cam" {
		t.Fatalf("third event = %+v, want wake for deleted-cam", ev3)
	}

	mu.Lock()
	gotOrder := slices.Clone(order)
	mu.Unlock()
	wantOrder := []string{"events#1", "state#1", "events#2", "state#2"}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("request order = %v, want %v (events MUST open before state on every connect)", gotOrder, wantOrder)
	}
}

func TestControllerStateMachineControlsSleepAutoReturnAndGating(t *testing.T) {
	hw := newFakeHW()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	var (
		starts   atomic.Int64
		activeMu sync.Mutex
		active   = map[string]int{}
	)
	factory := func(ctx context.Context, camID, stream string, w, h int, onFrame func(DecodedFrame), _ MetricFunc) error {
		starts.Add(1)
		activeMu.Lock()
		active[camID]++
		activeMu.Unlock()
		defer func() {
			activeMu.Lock()
			active[camID]--
			if active[camID] == 0 {
				delete(active, camID)
			}
			activeMu.Unlock()
		}()
		onFrame(DecodedFrame{CameraID: camID, Stream: stream, Width: w, Height: h, Pix: solidFrame(w, h, Color{0x30, 0x40, 0x50})})
		<-ctx.Done()
		return ctx.Err()
	}

	ctrl, err := NewController(hw, factory, ControllerOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	ctrl.connected = hw.DisplayConnected()
	ctrl.kernelWarn = hw.KernelWarning()
	ctrl.activeVT = hw.ActiveVT()
	defer ctrl.cleanup()

	ctx := t.Context()
	cams := []CameraInfo{
		{ID: "c1", Name: "Driveway", Online: true, SubWidth: 640, SubHeight: 360, MainWidth: 3840, MainHeight: 2160},
		{ID: "c2", Name: "Porch", Online: true, SubWidth: 640, SubHeight: 360, MainWidth: 1920, MainHeight: 1080},
		{ID: "c3", Name: "Yard", Online: true, SubWidth: 640, SubHeight: 360, MainWidth: 1920, MainHeight: 1080},
	}

	// 1. Gating: mode=="off" stays on tty1 and decodes nothing.
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "off", SetupReady: true, Cameras: cams}}, now)
	if hw.ActiveVT() != "tty1" || starts.Load() != 0 {
		t.Fatalf("mode=off took over VT (%s) or started decoders (%d)", hw.ActiveVT(), starts.Load())
	}

	// 2. Gating: !setup_ready stays on tty1.
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "wake", SetupReady: false, Cameras: cams}}, now)
	if hw.ActiveVT() != "tty1" || starts.Load() != 0 {
		t.Fatalf("!setup_ready took over VT (%s) or started decoders (%d)", hw.ActiveVT(), starts.Load())
	}

	// 3. Gating: 0 cameras stays on tty1.
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "wake", SetupReady: true, Cameras: nil}}, now)
	if hw.ActiveVT() != "tty1" || starts.Load() != 0 {
		t.Fatalf("0 cameras took over VT (%s) or started decoders (%d)", hw.ActiveVT(), starts.Load())
	}

	// 4. Eligible in "wake" mode: switches to tty8, shows launch hint alone, starts 3 grid decoders.
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "wake", SetupReady: true, Cameras: cams}}, now)
	if hw.ActiveVT() != "tty8" {
		t.Fatalf("expected switch to tty8, active=%s", hw.ActiveVT())
	}
	sc := ctrl.CurrentScene(now)
	if !sc.ControlsVisible || sc.FocusIndex != -1 || sc.SingleIndex != -1 {
		t.Fatalf("launch scene wrong: %+v", sc)
	}
	startsAfterLaunch := starts.Load()
	if startsAfterLaunch != 3 {
		t.Fatalf("expected 3 grid decoders started, got %d", startsAfterLaunch)
	}

	// 5. Arrow navigation & 3 s controls hide MUST NOT restart any decoder!
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyRight}, now.Add(500*time.Millisecond))
	if sc := ctrl.CurrentScene(now.Add(500 * time.Millisecond)); !sc.ControlsVisible || sc.FocusIndex != 0 {
		t.Fatalf("after KeyRight in grid: %+v", sc)
	}
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyRight}, now.Add(time.Second))
	if sc := ctrl.CurrentScene(now.Add(time.Second)); sc.FocusIndex != 1 {
		t.Fatalf("after second KeyRight in grid: focus=%d, want 1", sc.FocusIndex)
	}
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyLeft}, now.Add(1500*time.Millisecond))
	if sc := ctrl.CurrentScene(now.Add(1500 * time.Millisecond)); sc.FocusIndex != 0 {
		t.Fatalf("after KeyLeft in grid: focus=%d, want 0", sc.FocusIndex)
	}
	// Controls expire after 3 s from last key (1500ms + 3000ms = 4500ms).
	now = now.Add(4600 * time.Millisecond)
	ctrl.HandleControlsExpiry(now)
	if sc := ctrl.CurrentScene(now); sc.ControlsVisible || sc.FocusIndex != -1 {
		t.Fatalf("controls did not hide at expiry: %+v", sc)
	}
	if starts.Load() != startsAfterLaunch {
		t.Fatalf("focus/footer changes restarted decoders! starts=%d, want %d", starts.Load(), startsAfterLaunch)
	}

	// 6. Step 5 left c1 (index 0) selected across the 3 s controls expiry.
	// One Right moves to c2 (index 1); Enter opens c2; arrows in single mode switch cameras; 1-9 jump; 0/G returns to grid.
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyRight}, now) // c1 -> c2 (index 1)
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyEnter}, now) // single c2
	if sc := ctrl.CurrentScene(now); sc.SingleIndex != 1 || !sc.ControlsVisible {
		t.Fatalf("after Enter on focus 1: single=%d controls=%v focus=%d", sc.SingleIndex, sc.ControlsVisible, sc.FocusIndex)
	}
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyRight}, now) // single c3
	if sc := ctrl.CurrentScene(now); sc.SingleIndex != 2 {
		t.Fatalf("after Right in single mode: single=%d, want 2", sc.SingleIndex)
	}
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyDigit, Digit: 1}, now) // single c1
	if sc := ctrl.CurrentScene(now); sc.SingleIndex != 0 {
		t.Fatalf("after digit 1: single=%d, want 0", sc.SingleIndex)
	}
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyGrid}, now) // back to grid
	if sc := ctrl.CurrentScene(now); sc.SingleIndex != -1 {
		t.Fatalf("after 0/G: single=%d, want -1", sc.SingleIndex)
	}

	// 7. Wake sleep after 10 min inactivity: stops decoders, clears fb0, blanks powerdown.
	now = now.Add(10*time.Minute + time.Second)
	ctrl.StepVTAndTimers(ctx, now)
	if !ctrl.sleeping || !hw.fb.blanked {
		t.Fatalf("expected sleep + blank after 10m: sleeping=%v blanked=%v", ctrl.sleeping, hw.fb.blanked)
	}
	activeMu.Lock()
	activeWhileAsleep := len(active)
	activeMu.Unlock()
	if activeWhileAsleep != 0 {
		t.Fatalf("expected 0 active decoders while sleeping, got %d", activeWhileAsleep)
	}

	// 8. Wake on SSE wake event whose camera_id is NOT in the camera list!
	ctrl.HandleServerEvent(ctx, ServerEvent{Wake: &WakeEvent{CameraID: "unknown-removed-cam", Label: "person", At: now}}, now)
	if ctrl.sleeping || hw.fb.blanked {
		t.Fatalf("SSE wake did not unblank display: sleeping=%v blanked=%v", ctrl.sleeping, hw.fb.blanked)
	}

	// 9. Sleep again, then wake on keypress.
	now = now.Add(10*time.Minute + time.Second)
	ctrl.StepVTAndTimers(ctx, now)
	if !ctrl.sleeping {
		t.Fatal("expected second sleep")
	}
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyOther}, now.Add(time.Second))
	if ctrl.sleeping || hw.fb.blanked {
		t.Fatal("keypress did not wake sleeping display")
	}

	// 10. Mode "always" stays awake past 10 minutes.
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "always", SetupReady: true, Cameras: cams}}, now)
	now = now.Add(30 * time.Minute)
	ctrl.StepVTAndTimers(ctx, now)
	if ctrl.sleeping || hw.fb.blanked {
		t.Fatal("mode=always must not sleep after 30 minutes")
	}

	// 11. Esc switches to tty1 and stops decoders; 5-minute idle auto-return respects uid and atime!
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyEscape}, now)
	if hw.ActiveVT() != "tty1" {
		t.Fatalf("Esc did not switch to tty1: active=%s", hw.ActiveVT())
	}
	activeMu.Lock()
	activeOnTTY1 := len(active)
	activeMu.Unlock()
	if activeOnTTY1 != 0 {
		t.Fatalf("decoders still running on tty1: %d", activeOnTTY1)
	}
	// Logged-in user (uid=1000) after 10 min -> MUST stay on tty1.
	hw.mu.Lock()
	hw.tty1Stat = TTYStat{UID: 1000, Atime: now.Add(-20 * time.Minute)}
	hw.mu.Unlock()
	now = now.Add(10 * time.Minute)
	ctrl.StepVTAndTimers(ctx, now)
	if hw.ActiveVT() != "tty1" {
		t.Fatal("auto-returned to tty8 while user was logged in on tty1 (uid != 0)")
	}
	// User logs out (uid=0), but typed 2 min ago -> MUST stay on tty1.
	hw.mu.Lock()
	hw.tty1Stat = TTYStat{UID: 0, Atime: now.Add(-2 * time.Minute)}
	hw.mu.Unlock()
	ctrl.StepVTAndTimers(ctx, now)
	if hw.ActiveVT() != "tty1" {
		t.Fatal("auto-returned to tty8 while tty1 atime < 5 minutes")
	}
	// 3.5 minutes later (total 5.5 min since atime) -> MUST auto-return to tty8!
	now = now.Add(4 * time.Minute)
	ctrl.StepVTAndTimers(ctx, now)
	if hw.ActiveVT() != "tty8" {
		t.Fatalf("expected auto-return to tty8 after 5 min idle on tty1, active=%s", hw.ActiveVT())
	}

	// 12. Kernel warning switches back to tty1 and stops decoders.
	hw.mu.Lock()
	hw.kernelWarn = true
	hw.mu.Unlock()
	ctrl.StepEnvironment(ctx, now.Add(2*time.Second))
	if hw.ActiveVT() != "tty1" {
		t.Fatalf("kernel warning did not return to tty1: active=%s", hw.ActiveVT())
	}
	// Clear kernel warning -> returns to tty8.
	hw.mu.Lock()
	hw.kernelWarn = false
	hw.mu.Unlock()
	ctrl.StepEnvironment(ctx, now.Add(4*time.Second))
	if hw.ActiveVT() != "tty8" {
		t.Fatalf("clearing kernel warning did not restore tty8: active=%s", hw.ActiveVT())
	}

	// 13. Resolution change reopens /dev/fb0 cleanly.
	prevOpens := hw.openCount
	hw.mu.Lock()
	hw.fbW, hw.fbH = 1920, 1080
	hw.fb.mu.Lock()
	hw.fb.changed = true
	hw.fb.mu.Unlock()
	hw.mu.Unlock()
	ctrl.StepEnvironment(ctx, now.Add(6*time.Second))
	if hw.openCount != prevOpens+1 || ctrl.canvas.Width != 1920 || ctrl.canvas.Height != 1080 {
		t.Fatalf("resolution change did not reopen fb0 cleanly: opens=%d->%d canvas=%dx%d", prevOpens, hw.openCount, ctrl.canvas.Width, ctrl.canvas.Height)
	}

	// 14. Verify EVERY single framebuffer flush occurred ONLY while activeVT == "tty8".
	hw.fb.mu.Lock()
	for _, vt := range hw.fb.flushActive {
		if vt != "tty8" {
			t.Fatalf("flushed framebuffer while active VT was %q!", vt)
		}
	}
	hw.fb.mu.Unlock()
}

func TestControllerMissingFramebufferExitsCleanly(t *testing.T) {
	hw := newFakeHW()
	hw.noFB = true
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	ctrl, err := NewController(hw, func(context.Context, string, string, int, int, func(DecodedFrame), MetricFunc) error {
		return nil
	}, ControllerOptions{Now: func() time.Time { return now }, NoFBRetryLimit: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctrl.connected = true
	ctrl.activeVT = "tty1"

	st := DisplayState{Mode: "always", SetupReady: true, Cameras: []CameraInfo{{ID: "c1", Name: "Cam", Online: true}}}
	ctrl.HandleServerEvent(t.Context(), ServerEvent{State: &st}, now)
	if ctrl.exitCleanly {
		t.Fatal("exited before retry limit")
	}
	ctrl.StepEnvironment(t.Context(), now.Add(2*time.Second))
	if !ctrl.exitCleanly {
		t.Fatal("expected clean exit after NoFBRetryLimit retries with missing /dev/fb0")
	}
	if hw.ActiveVT() != "tty1" {
		t.Fatalf("missing /dev/fb0 switched away from tty1: active=%s", hw.ActiveVT())
	}
}

func TestControllerNeverPullsUserOffTTY2(t *testing.T) {
	hw := newFakeHW()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	ctrl, err := NewController(hw, func(ctx context.Context, _, _ string, _, _ int, _ func(DecodedFrame), _ MetricFunc) error {
		<-ctx.Done()
		return ctx.Err()
	}, ControllerOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	ctrl.connected = true
	ctrl.activeVT = "tty1"

	ctx := t.Context()
	cams := []CameraInfo{{ID: "c1", Name: "Driveway", Online: true}}
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "always", SetupReady: true, Cameras: cams}}, now)
	if hw.ActiveVT() != "tty8" || !ctrl.wasOnWall {
		t.Fatalf("expected active wall on tty8, active=%s wasOnWall=%v", hw.ActiveVT(), ctrl.wasOnWall)
	}

	// Simulate user switching directly to tty2 via Ctrl+Alt+F2 BEFORE the 100 ms VT poll ran
	// (so ctrl.wasOnWall is STILL stale true while hw.ActiveVT() is live "tty2").
	hw.mu.Lock()
	hw.activeVT = "tty2"
	hw.switches = nil
	hw.mu.Unlock()

	// 1. deactivateWall() (triggered by mode=off) must NOT pull user from tty2 to tty1.
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "off", SetupReady: true, Cameras: cams}}, now.Add(50*time.Millisecond))
	hw.mu.Lock()
	gotVT := hw.activeVT
	gotSwitches := slices.Clone(hw.switches)
	hw.mu.Unlock()
	if gotVT != "tty2" || len(gotSwitches) != 0 {
		t.Fatalf("deactivateWall pulled user off tty2! active=%s switches=%v", gotVT, gotSwitches)
	}

	// Re-enter wall, move user to tty2 again with stale wasOnWall=true, and test cleanup().
	hw.mu.Lock()
	hw.activeVT = "tty1"
	hw.mu.Unlock()
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "always", SetupReady: true, Cameras: cams}}, now.Add(time.Second))
	if hw.ActiveVT() != "tty8" {
		t.Fatalf("expected return to tty8, active=%s", hw.ActiveVT())
	}
	hw.mu.Lock()
	hw.activeVT = "tty2"
	hw.switches = nil
	hw.mu.Unlock()

	ctrl.cleanup()
	hw.mu.Lock()
	gotVT = hw.activeVT
	gotSwitches = slices.Clone(hw.switches)
	hw.mu.Unlock()
	if gotVT != "tty2" || len(gotSwitches) != 0 {
		t.Fatalf("cleanup pulled user off tty2! active=%s switches=%v", gotVT, gotSwitches)
	}
}

func TestControllerInitialSwitchRespectsRecentTTY1Typing(t *testing.T) {
	hw := newFakeHW()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	// User typed on tty1 10 seconds ago (< 60 s initial idle threshold).
	hw.tty1Stat = TTYStat{UID: 0, Atime: now.Add(-10 * time.Second)}

	ctrl, err := NewController(hw, func(ctx context.Context, _, _ string, _, _ int, _ func(DecodedFrame), _ MetricFunc) error {
		<-ctx.Done()
		return ctx.Err()
	}, ControllerOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	ctrl.connected = true
	ctrl.activeVT = "tty1"
	defer ctrl.cleanup()

	ctx := t.Context()
	cams := []CameraInfo{{ID: "c1", Name: "Driveway", Online: true}}

	// Initial state arrives while user is mid-typing at tty1 login prompt -> MUST NOT switch!
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "always", SetupReady: true, Cameras: cams}}, now)
	if hw.ActiveVT() != "tty1" {
		t.Fatalf("initial switch yanked user off tty1 while typing 10s ago! active=%s", hw.ActiveVT())
	}

	// Still under 60 s (50 s since atime) -> MUST still stay on tty1.
	now = now.Add(40 * time.Second)
	ctrl.StepVTAndTimers(ctx, now)
	if hw.ActiveVT() != "tty1" {
		t.Fatalf("initial switch yanked user off tty1 at 50s idle! active=%s", hw.ActiveVT())
	}

	// Once 60+ s idle with uid == 0 -> switches cleanly to tty8.
	now = now.Add(15 * time.Second) // 65 s since atime
	ctrl.StepVTAndTimers(ctx, now)
	if hw.ActiveVT() != "tty8" {
		t.Fatalf("expected switch to tty8 after 65s idle on tty1, active=%s", hw.ActiveVT())
	}
}

func TestControllerSelectionPersistsAcrossTimeoutAndGridReturn(t *testing.T) {
	hw := newFakeHW()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	ctrl, err := NewController(hw, func(ctx context.Context, _, _ string, _, _ int, _ func(DecodedFrame), _ MetricFunc) error {
		<-ctx.Done()
		return ctx.Err()
	}, ControllerOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	ctrl.connected = true
	ctrl.activeVT = "tty1"
	defer ctrl.cleanup()

	ctx := t.Context()
	cams := []CameraInfo{
		{ID: "c1", Name: "Cam 1", Online: true},
		{ID: "c2", Name: "Cam 2", Online: true},
		{ID: "c3", Name: "Cam 3", Online: true},
	}
	ctrl.HandleServerEvent(ctx, ServerEvent{State: &DisplayState{Mode: "always", SetupReady: true, Cameras: cams}}, now)
	if hw.ActiveVT() != "tty8" {
		t.Fatalf("expected tty8, got %s", hw.ActiveVT())
	}

	// Flow A: Select camera 2 -> wait > 3 s so focus hides -> press Enter -> MUST open camera 2!
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyRight}, now) // c1 (index 0)
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyRight}, now) // c2 (index 1)
	if sc := ctrl.CurrentScene(now); sc.FocusIndex != 1 || !sc.ControlsVisible {
		t.Fatalf("expected focus on camera 2 (index 1), got %+v", sc)
	}
	now = now.Add(4 * time.Second)
	ctrl.HandleControlsExpiry(now)
	if sc := ctrl.CurrentScene(now); sc.ControlsVisible || sc.FocusIndex != -1 {
		t.Fatalf("expected focus hidden after 3 s timeout, got %+v", sc)
	}
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyEnter}, now)
	if sc := ctrl.CurrentScene(now); sc.SingleIndex != 1 {
		t.Fatalf("Enter after 3 s focus timeout opened index %d, want camera 2 (index 1)", sc.SingleIndex)
	}

	// Flow B: Open camera 3 -> press 0 (grid) -> selection stays on camera 3; Enter reopens camera 3!
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyDigit, Digit: 3}, now)
	if sc := ctrl.CurrentScene(now); sc.SingleIndex != 2 {
		t.Fatalf("digit 3 opened index %d, want 2", sc.SingleIndex)
	}
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyGrid}, now)
	if sc := ctrl.CurrentScene(now); sc.SingleIndex != -1 || sc.FocusIndex != 2 || !sc.ControlsVisible {
		t.Fatalf("0/G from camera 3 did not restore camera 3 selection in grid: %+v", sc)
	}
	// Even after focus hides again at 3 s, Enter still reopens camera 3.
	now = now.Add(4 * time.Second)
	ctrl.HandleControlsExpiry(now)
	ctrl.HandleKey(ctx, KeyEvent{Kind: KeyEnter}, now)
	if sc := ctrl.CurrentScene(now); sc.SingleIndex != 2 {
		t.Fatalf("Enter after returning from camera 3 opened index %d, want camera 3 (index 2)", sc.SingleIndex)
	}
}
