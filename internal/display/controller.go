package display

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const (
	// ControlsTimeout is the single monotonic timeout for grid/single-camera overlays.
	ControlsTimeout = 3 * time.Second
	// WakeSleepTimeout is the inactivity timeout in "wake" mode before blanking the display.
	WakeSleepTimeout = 10 * time.Minute
	// TTY1ReturnTimeout is the idle timeout on tty1 (with uid == 0) before returning to tty8.
	TTY1ReturnTimeout = 5 * time.Minute
	// TTY1InitialIdleTimeout prevents startup/restarts from yanking someone mid-typing on tty1.
	TTY1InitialIdleTimeout = 60 * time.Second

	defaultPollInterval   = 2 * time.Second
	defaultVTPollInterval = 100 * time.Millisecond
	defaultFrameInterval  = 33 * time.Millisecond // ~30 fps flush ceiling
	defaultNoFBRetryLimit = 3
)

// ControllerOptions configures a Controller (defaults are used for zero values).
type ControllerOptions struct {
	Now                    func() time.Time
	ControlsTimeout        time.Duration
	WakeSleepTimeout       time.Duration
	TTY1ReturnTimeout      time.Duration
	TTY1InitialIdleTimeout time.Duration
	PollInterval           time.Duration
	VTPollInterval         time.Duration
	FrameInterval          time.Duration
	NoFBRetryLimit         int
}

func (o ControllerOptions) withDefaults() ControllerOptions {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ControlsTimeout <= 0 {
		o.ControlsTimeout = ControlsTimeout
	}
	if o.WakeSleepTimeout <= 0 {
		o.WakeSleepTimeout = WakeSleepTimeout
	}
	if o.TTY1ReturnTimeout <= 0 {
		o.TTY1ReturnTimeout = TTY1ReturnTimeout
	}
	if o.TTY1InitialIdleTimeout <= 0 {
		o.TTY1InitialIdleTimeout = TTY1InitialIdleTimeout
	}
	if o.PollInterval <= 0 {
		o.PollInterval = defaultPollInterval
	}
	if o.VTPollInterval <= 0 {
		o.VTPollInterval = defaultVTPollInterval
	}
	if o.FrameInterval <= 0 {
		o.FrameInterval = defaultFrameInterval
	}
	if o.NoFBRetryLimit <= 0 {
		o.NoFBRetryLimit = defaultNoFBRetryLimit
	}
	return o
}

// Controller drives the local camera wall state machine, framebuffer rendering,
// VT transitions, sleep/wake power management, and decoder pool lifecycle.
type Controller struct {
	hw   Hardware
	pool *DecoderPool
	tr   *TextRenderer
	opts ControllerOptions

	canvas *Canvas
	fb     Framebuffer

	// Authoritative server state from /api/v1/display/state and /api/v1/display/events.
	hasState    bool
	serverState DisplayState

	// Environment state polled from sysfs/procfs/run.
	connected  bool
	kernelWarn bool
	activeVT   string

	// View and controls state.
	// selectedCameraID persists across 3 s focus timeout and 0/G return from full screen;
	// focusVisible tracks whether the white focus stroke and footer camera name are drawn.
	singleCamID      string // "" in grid mode; camera ID in single-camera mode
	selectedCameraID string // persistent grid selection, independent of focusVisible
	focusVisible     bool
	controlsUntil    time.Time

	// Sleep/wake & VT lifecycle state.
	wasOnWall         bool
	wantInitialSwitch bool
	sleeping          bool
	lastWakeActivity  time.Time
	tty1WaitSince     time.Time
	noFBCount         int

	// Frame dirty tracking, compositor-owned frame copies, & render pacing.
	frameBufs   map[string]DecodedFrame
	dirtyCh     chan struct{}
	needRender  bool
	lastRender  time.Time
	exitCleanly bool
}

// NewController constructs a Controller with the given Hardware, DecoderFactory, and options.
func NewController(hw Hardware, factory DecoderFactory, opts ControllerOptions) (*Controller, error) {
	tr, err := NewTextRenderer()
	if err != nil {
		return nil, err
	}
	c := &Controller{
		hw:                hw,
		tr:                tr,
		opts:              opts.withDefaults(),
		wantInitialSwitch: true,
		frameBufs:         make(map[string]DecodedFrame),
		dirtyCh:           make(chan struct{}, 1),
	}
	c.pool = NewDecoderPool(factory, func(_ DecodedFrame) {
		select {
		case c.dirtyCh <- struct{}{}:
		default:
		}
	})
	c.pool.now = c.opts.Now
	return c, nil
}

// Run executes the display controller loop until ctx is cancelled or the kernel lacks /dev/fb0.
// It always exits cleanly (nil) on cancellation or missing /dev/fb0 so jiris-display.service
// never enters a failed state.
func (c *Controller) Run(ctx context.Context, events <-chan ServerEvent, keys <-chan KeyEvent) error {
	c.connected = c.hw.DisplayConnected()
	c.kernelWarn = c.hw.KernelWarning()
	c.activeVT = c.hw.ActiveVT()

	c.hw.Notify("READY=1")
	defer c.cleanup()

	envTicker := time.NewTicker(c.opts.PollInterval)
	defer envTicker.Stop()

	vtTicker := time.NewTicker(c.opts.VTPollInterval)
	defer vtTicker.Stop()

	renderTicker := time.NewTicker(c.opts.FrameInterval)
	defer renderTicker.Stop()

	var wdTicker *time.Ticker
	var wdCh <-chan time.Time
	if wd := c.hw.WatchdogInterval(); wd > 0 {
		wdTicker = time.NewTicker(wd)
		defer wdTicker.Stop()
		wdCh = wdTicker.C
	}

	controlsTimer := time.NewTimer(time.Hour)
	controlsTimer.Stop()
	defer controlsTimer.Stop()

	resetControlsTimer := func(now time.Time) {
		if !controlsTimer.Stop() {
			select {
			case <-controlsTimer.C:
			default:
			}
		}
		if !c.controlsUntil.IsZero() {
			rem := c.controlsUntil.Sub(now)
			if rem <= 0 {
				rem = time.Millisecond
			}
			controlsTimer.Reset(rem)
		}
	}

	for {
		if c.exitCleanly {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil

		case <-wdCh:
			c.hw.Notify("WATCHDOG=1")

		case ev, ok := <-events:
			if !ok {
				return nil
			}
			now := c.opts.Now()
			prevUntil := c.controlsUntil
			c.HandleServerEvent(ctx, ev, now)
			if c.controlsUntil != prevUntil {
				resetControlsTimer(now)
			}

		case key, ok := <-keys:
			if !ok {
				keys = nil
				continue
			}
			now := c.opts.Now()
			prevUntil := c.controlsUntil
			c.HandleKey(ctx, key, now)
			if c.controlsUntil != prevUntil {
				resetControlsTimer(now)
			}

		case <-controlsTimer.C:
			c.HandleControlsExpiry(c.opts.Now())

		case <-c.dirtyCh:
			c.needRender = true
			now := c.opts.Now()
			if now.Sub(c.lastRender) >= c.opts.FrameInterval {
				c.renderIfActive(now)
			}

		case <-renderTicker.C:
			if c.needRender {
				c.renderIfActive(c.opts.Now())
			}

		case <-vtTicker.C:
			now := c.opts.Now()
			prevUntil := c.controlsUntil
			c.StepVTAndTimers(ctx, now)
			if c.controlsUntil != prevUntil {
				resetControlsTimer(now)
			}

		case <-envTicker.C:
			now := c.opts.Now()
			prevUntil := c.controlsUntil
			c.StepEnvironment(ctx, now)
			if c.controlsUntil != prevUntil {
				resetControlsTimer(now)
			}
		}
	}
}

func (c *Controller) cleanup() {
	c.hw.Notify("STOPPING=1")
	c.pool.StopAll()
	onTTY8 := c.hw.ActiveVT() == "tty8"
	if c.fb != nil {
		if c.sleeping && onTTY8 {
			_ = c.fb.Blank(false)
		}
		_ = c.fb.Close()
		c.fb = nil
	}
	c.hw.RestoreVT()
	// Check live ActiveVT() only so a user who already switched to tty2 is never pulled to tty1.
	if c.hw.ActiveVT() == "tty8" {
		_ = c.hw.SwitchVT(1)
	}
}

// IsEligible reports whether the local camera wall is allowed to display right now.
func (c *Controller) IsEligible() bool {
	if !c.hasState {
		return false
	}
	if c.serverState.Mode != "wake" && c.serverState.Mode != "always" {
		return false
	}
	if !c.serverState.SetupReady {
		return false
	}
	if len(c.serverState.Cameras) == 0 {
		return false
	}
	if c.kernelWarn {
		return false
	}
	return c.connected
}

// HandleServerEvent applies a DisplayState snapshot/update or WakeEvent from display.sock.
func (c *Controller) HandleServerEvent(ctx context.Context, ev ServerEvent, now time.Time) {
	if ev.State != nil {
		prevMode := c.serverState.Mode
		prevOnline := make(map[string]bool, len(c.serverState.Cameras))
		for _, cam := range c.serverState.Cameras {
			prevOnline[cam.ID] = cam.Online
		}

		c.hasState = true
		c.serverState = *ev.State

		// Drop cached frames for cameras that just went offline so Offline state displays immediately.
		for _, cam := range c.serverState.Cameras {
			if !cam.Online || !prevOnline[cam.ID] {
				if !cam.Online {
					c.pool.ClearFrame(cam.ID)
				}
			}
		}

		// If the pinned single camera or selected camera was removed, clear it cleanly.
		if c.singleCamID != "" && c.cameraIndex(c.singleCamID) < 0 {
			c.singleCamID = ""
			c.focusVisible = false
		}
		if c.selectedCameraID != "" && c.cameraIndex(c.selectedCameraID) < 0 {
			c.selectedCameraID = ""
			c.focusVisible = false
		}

		// Switching mode to "always" wakes immediately; switching from "off" to "wake" starts awake.
		if c.serverState.Mode == "always" && c.sleeping {
			c.wakeDisplay(ctx, now)
		} else if prevMode != "wake" && c.serverState.Mode == "wake" {
			c.lastWakeActivity = now
			if c.sleeping {
				c.wakeDisplay(ctx, now)
			}
		}

		c.reconcileAll(ctx, now)
		c.renderIfActive(now)
	}

	if ev.Wake != nil {
		// Do NOT assume ev.Wake.CameraID is in c.serverState.Cameras.
		c.lastWakeActivity = now
		if c.sleeping && c.wasOnWall && c.IsEligible() {
			c.wakeDisplay(ctx, now)
		}
	}
}

// HandleKey processes one keypress from tty8.
func (c *Controller) HandleKey(ctx context.Context, key KeyEvent, now time.Time) {
	if !c.IsEligible() {
		return
	}
	c.activeVT = c.hw.ActiveVT()
	if c.activeVT != "tty8" {
		return
	}

	c.lastWakeActivity = now

	if key.Kind == KeyEscape || key.Kind == KeyLogin {
		c.leaveWallToTTY1(now)
		return
	}

	if c.sleeping {
		c.wakeDisplay(ctx, now)
	}

	n := len(c.serverState.Cameras)
	if n == 0 {
		return
	}

	inSingle := n == 1 || c.singleCamID != ""

	switch key.Kind {
	case KeyDigit:
		idx := key.Digit - 1
		if idx >= 0 && idx < n {
			c.singleCamID = c.serverState.Cameras[idx].ID
			c.selectedCameraID = c.singleCamID
			c.focusVisible = false
			c.controlsUntil = now.Add(c.opts.ControlsTimeout)
			c.reconcileDecoders(ctx)
			c.renderIfActive(now)
		} else {
			c.controlsUntil = now.Add(c.opts.ControlsTimeout)
			c.renderIfActive(now)
		}

	case KeyGrid:
		if n >= 2 {
			if c.singleCamID != "" {
				// Restore selection to the camera just viewed in full screen.
				c.selectedCameraID = c.singleCamID
				c.singleCamID = ""
				c.focusVisible = true
				c.reconcileDecoders(ctx)
			} else if c.cameraIndex(c.selectedCameraID) >= 0 {
				c.focusVisible = true
			}
		}
		c.controlsUntil = now.Add(c.opts.ControlsTimeout)
		c.renderIfActive(now)

	case KeyLeft, KeyRight:
		delta := 1
		if key.Kind == KeyLeft {
			delta = -1
		}
		if inSingle {
			cur := 0
			if idx := c.cameraIndex(c.singleCamID); idx >= 0 {
				cur = idx
			}
			next := (cur + delta + n) % n
			c.singleCamID = c.serverState.Cameras[next].ID
			c.selectedCameraID = c.singleCamID
			c.focusVisible = false
			c.controlsUntil = now.Add(c.opts.ControlsTimeout)
			c.reconcileDecoders(ctx)
			c.renderIfActive(now)
		} else {
			// Grid mode: move focus stroke + show footer WITHOUT restarting any decoder!
			cur := c.cameraIndex(c.selectedCameraID)
			var next int
			if cur < 0 {
				if key.Kind == KeyLeft {
					next = n - 1
				} else {
					next = 0
				}
			} else {
				next = (cur + delta + n) % n
			}
			c.selectedCameraID = c.serverState.Cameras[next].ID
			c.focusVisible = true
			c.controlsUntil = now.Add(c.opts.ControlsTimeout)
			c.renderIfActive(now)
		}

	case KeyEnter:
		if !inSingle {
			idx := c.cameraIndex(c.selectedCameraID)
			if idx < 0 {
				idx = 0
			}
			c.singleCamID = c.serverState.Cameras[idx].ID
			c.selectedCameraID = c.singleCamID
			c.focusVisible = false
			c.controlsUntil = now.Add(c.opts.ControlsTimeout)
			c.reconcileDecoders(ctx)
			c.renderIfActive(now)
		} else {
			c.controlsUntil = now.Add(c.opts.ControlsTimeout)
			c.renderIfActive(now)
		}

	case KeyOther:
		c.controlsUntil = now.Add(c.opts.ControlsTimeout)
		c.renderIfActive(now)
	}
}

// HandleControlsExpiry crisply hides temporary controls in one frame with no decoder restart.
// selectedCameraID is preserved so pressing Enter later still opens the selected camera.
func (c *Controller) HandleControlsExpiry(now time.Time) {
	if c.controlsUntil.IsZero() || now.Before(c.controlsUntil) {
		return
	}
	c.controlsUntil = time.Time{}
	c.focusVisible = false
	c.renderIfActive(now)
}

// StepVTAndTimers checks active VT transitions, controls expiry, wake sleep timeout,
// and tty1 5-minute idle auto-return.
func (c *Controller) StepVTAndTimers(ctx context.Context, now time.Time) {
	if !c.controlsUntil.IsZero() && !now.Before(c.controlsUntil) {
		c.HandleControlsExpiry(now)
	}

	c.activeVT = c.hw.ActiveVT()

	if !c.IsEligible() {
		if c.wasOnWall || c.fb != nil {
			c.deactivateWall()
		}
		return
	}

	if c.activeVT == "tty8" {
		if !c.wasOnWall {
			// User switched back to tty8 manually (e.g. Ctrl+Alt+F8).
			c.enterWallOnTTY8(ctx, now)
			return
		}
		// Check 10-minute wake sleep timeout.
		if c.serverState.Mode == "wake" && !c.sleeping && !c.lastWakeActivity.IsZero() &&
			now.Sub(c.lastWakeActivity) >= c.opts.WakeSleepTimeout {
			c.sleepDisplay()
		}
		return
	}

	// Not on tty8 (e.g. tty1 or tty2).
	if c.wasOnWall {
		// User switched away from tty8 via Ctrl+Alt+F1/F2.
		c.pool.StopAll()
		c.wasOnWall = false
		c.sleeping = false
		c.tty1WaitSince = now
	}

	if c.activeVT == "tty1" {
		c.maybeReturnFromTTY1(ctx, now)
	}
}

// StepEnvironment re-checks DRM connectors, laptop lid state, kernel warnings,
// and framebuffer hot-plug / resolution changes every 2 s.
func (c *Controller) StepEnvironment(ctx context.Context, now time.Time) {
	prevConnected := c.connected
	c.connected = c.hw.DisplayConnected()
	c.kernelWarn = c.hw.KernelWarning()
	c.activeVT = c.hw.ActiveVT()

	if !c.IsEligible() {
		c.deactivateWall()
		return
	}

	// Monitor hot-plugged or framebuffer resolution changed while active.
	if c.fb != nil {
		if !prevConnected && c.connected {
			c.reopenFramebuffer(ctx, now)
		} else if changed, err := c.fb.CheckChanged(); err != nil || changed {
			c.reopenFramebuffer(ctx, now)
		}
	}

	c.reconcileAll(ctx, now)
}

func (c *Controller) reconcileAll(ctx context.Context, now time.Time) {
	if !c.IsEligible() {
		c.deactivateWall()
		return
	}
	c.activeVT = c.hw.ActiveVT()
	if c.activeVT == "tty8" {
		if !c.wasOnWall {
			c.enterWallOnTTY8(ctx, now)
		} else if !c.sleeping {
			c.reconcileDecoders(ctx)
		}
		return
	}
	if c.activeVT == "tty1" {
		c.maybeReturnFromTTY1(ctx, now)
	}
}

func (c *Controller) maybeReturnFromTTY1(ctx context.Context, now time.Time) {
	st, err := c.hw.StatTTY1()
	if err != nil || st.UID != 0 {
		// Somebody is logged in on tty1 (uid != 0) or tty1 cannot be inspected: never yank away.
		return
	}
	if c.wantInitialSwitch {
		// Never yank someone mid-typing at the tty1 login prompt on startup, restart, or mode change.
		if !st.Atime.IsZero() {
			age := now.Sub(st.Atime)
			if age >= -time.Second && age < c.opts.TTY1InitialIdleTimeout {
				return
			}
		}
		c.switchAndEnterWall(ctx, now)
		return
	}
	idleSince := c.tty1WaitSince
	if !st.Atime.IsZero() && st.Atime.After(idleSince) && !st.Atime.After(now.Add(time.Second)) {
		idleSince = st.Atime
	}
	if !idleSince.IsZero() && now.Sub(idleSince) >= c.opts.TTY1ReturnTimeout {
		c.switchAndEnterWall(ctx, now)
	}
}

func (c *Controller) switchAndEnterWall(ctx context.Context, now time.Time) {
	if !c.ensureFramebuffer() {
		return
	}
	if err := c.hw.SwitchVT(8); err != nil {
		slog.Debug("cannot switch to tty8", "error", err)
		return
	}
	// Wait briefly for the kernel to finish switching active VT to tty8 before painting.
	deadline := time.Now().Add(time.Second)
	for {
		c.activeVT = c.hw.ActiveVT()
		if c.activeVT == "tty8" || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c.activeVT != "tty8" {
		return
	}
	c.enterWallOnTTY8(ctx, now)
}

func (c *Controller) enterWallOnTTY8(ctx context.Context, now time.Time) {
	if !c.ensureFramebuffer() {
		return
	}
	c.hw.PrepareWallVT()
	_ = c.fb.Blank(false)
	_ = c.fb.ClearBlack()
	c.wasOnWall = true
	c.wantInitialSwitch = false
	c.sleeping = false
	c.lastWakeActivity = now
	c.focusVisible = false
	c.controlsUntil = now.Add(c.opts.ControlsTimeout)
	c.reconcileDecoders(ctx)
	c.renderIfActive(now)
}

func (c *Controller) leaveWallToTTY1(now time.Time) {
	c.pool.StopAll()
	if c.sleeping && c.fb != nil && c.hw.ActiveVT() == "tty8" {
		_ = c.fb.Blank(false)
	}
	c.sleeping = false
	c.wasOnWall = false
	c.wantInitialSwitch = false
	c.controlsUntil = time.Time{}
	c.focusVisible = false
	c.tty1WaitSince = now
	if c.hw.ActiveVT() == "tty8" {
		_ = c.hw.SwitchVT(1)
	}
	c.activeVT = c.hw.ActiveVT()
}

func (c *Controller) deactivateWall() {
	c.pool.StopAll()
	c.sleeping = false
	c.controlsUntil = time.Time{}
	c.focusVisible = false
	// Check live ActiveVT() only (never stale wasOnWall) so a user on tty2 is never pulled to tty1.
	onTTY8 := c.hw.ActiveVT() == "tty8"
	if c.fb != nil {
		if onTTY8 {
			_ = c.fb.Blank(false)
		}
		_ = c.fb.Close()
		c.fb = nil
	}
	if onTTY8 {
		_ = c.hw.SwitchVT(1)
	}
	c.wasOnWall = false
	c.wantInitialSwitch = true
}

func (c *Controller) sleepDisplay() {
	c.sleeping = true
	c.controlsUntil = time.Time{}
	c.focusVisible = false
	c.pool.StopAll()
	if c.fb != nil && c.hw.ActiveVT() == "tty8" {
		_ = c.fb.ClearBlack()
		_ = c.fb.Blank(true)
	}
}

func (c *Controller) wakeDisplay(ctx context.Context, now time.Time) {
	c.sleeping = false
	c.lastWakeActivity = now
	if c.fb != nil && c.hw.ActiveVT() == "tty8" {
		_ = c.fb.Blank(false)
		if changed, err := c.fb.CheckChanged(); err != nil || changed {
			c.reopenFramebuffer(ctx, now)
			return
		}
	}
	c.reconcileDecoders(ctx)
	c.renderIfActive(now)
}

func (c *Controller) ensureFramebuffer() bool {
	if c.fb != nil {
		return true
	}
	fb, err := c.hw.OpenFB()
	if err != nil {
		if errors.Is(err, ErrNoFramebuffer) {
			c.noFBCount++
			if c.noFBCount >= c.opts.NoFBRetryLimit {
				slog.Info("no /dev/fb0 framebuffer available; leaving login screen cleanly")
				c.exitCleanly = true
			}
			return false
		}
		slog.Debug("cannot open framebuffer", "error", err)
		return false
	}
	c.noFBCount = 0
	c.fb = fb
	info := fb.Info()
	if c.canvas == nil {
		c.canvas = NewCanvas(info.Width, info.Height)
	} else {
		c.canvas.Resize(info.Width, info.Height)
	}
	return true
}

func (c *Controller) reopenFramebuffer(ctx context.Context, now time.Time) {
	if c.fb != nil {
		_ = c.fb.Close()
		c.fb = nil
	}
	if !c.ensureFramebuffer() {
		return
	}
	if c.hw.ActiveVT() == "tty8" && !c.sleeping {
		_ = c.fb.Blank(false)
		_ = c.fb.ClearBlack()
		c.reconcileDecoders(ctx)
		c.renderIfActive(now)
	}
}

func (c *Controller) cameraIndex(id string) int {
	for i, cam := range c.serverState.Cameras {
		if cam.ID == id {
			return i
		}
	}
	return -1
}

// desiredDecoderTargets computes active decoder targets using REST grid tile dimensions
// (footerVisible == false) so temporary focus/footer changes NEVER restart ffmpeg.
func (c *Controller) desiredDecoderTargets() []DecoderTarget {
	if !c.IsEligible() || !c.wasOnWall || c.sleeping || c.fb == nil {
		return nil
	}
	cams := c.serverState.Cameras
	n := len(cams)
	if n == 0 {
		return nil
	}
	info := c.fb.Info()
	if info.Width <= 0 || info.Height <= 0 {
		return nil
	}

	singleIdx := -1
	if n == 1 {
		singleIdx = 0
	} else if c.singleCamID != "" {
		singleIdx = c.cameraIndex(c.singleCamID)
	}

	if singleIdx >= 0 {
		cam := cams[singleIdx]
		if !cam.Online {
			return nil
		}
		distinctMain := cam.MainWidth == 0 || cam.SubWidth == 0 ||
			cam.MainWidth != cam.SubWidth || cam.MainHeight != cam.SubHeight
		return []DecoderTarget{{
			CameraID:        cam.ID,
			Width:           info.Width,
			Height:          info.Height,
			Single:          true,
			HasDistinctMain: distinctMain,
		}}
	}

	// Grid mode: always decode at rest tile sizes (footerVisible == false).
	rest := ComputeGrid(n, info.Width, info.Height, false)
	targets := make([]DecoderTarget, 0, n)
	for i, cam := range cams {
		if !cam.Online || i >= len(rest.Tiles) {
			continue
		}
		r := rest.Tiles[i]
		if r.Dx() > 0 && r.Dy() > 0 {
			targets = append(targets, DecoderTarget{
				CameraID: cam.ID,
				Width:    r.Dx(),
				Height:   r.Dy(),
				Single:   false,
			})
		}
	}
	return targets
}

func (c *Controller) reconcileDecoders(ctx context.Context) {
	c.pool.Reconcile(ctx, c.desiredDecoderTargets())
}

// CurrentScene builds the Scene snapshot for composition using genuinely immutable frame copies.
func (c *Controller) CurrentScene(now time.Time) Scene {
	return c.buildScene(now, c.pool.SnapshotFrames())
}

func (c *Controller) buildScene(now time.Time, frames map[string]DecodedFrame) Scene {
	cams := c.serverState.Cameras
	renders := make([]CameraRender, len(cams))
	for i, cam := range cams {
		r := CameraRender{
			ID:     cam.ID,
			Name:   cam.Name,
			Online: cam.Online,
		}
		if cam.Online {
			if f, ok := frames[cam.ID]; ok {
				r.Frame = f.Pix
				r.FrameW = f.Width
				r.FrameH = f.Height
			}
		}
		renders[i] = r
	}
	singleIdx := -1
	if len(cams) == 1 {
		singleIdx = 0
	} else if c.singleCamID != "" {
		singleIdx = c.cameraIndex(c.singleCamID)
	}
	controls := !c.controlsUntil.IsZero() && now.Before(c.controlsUntil)
	focus := -1
	if controls && singleIdx < 0 && c.focusVisible {
		if idx := c.cameraIndex(c.selectedCameraID); idx >= 0 {
			focus = idx
		}
	}
	return Scene{
		Cameras:         renders,
		SingleIndex:     singleIdx,
		ControlsVisible: controls,
		FocusIndex:      focus,
	}
}

func (c *Controller) renderIfActive(now time.Time) {
	if !c.IsEligible() || !c.wasOnWall || c.sleeping || c.fb == nil || c.canvas == nil {
		c.needRender = false
		return
	}
	// Safety invariant: NEVER write to /dev/fb0 unless tty8 is active.
	if c.hw.ActiveVT() != "tty8" {
		c.needRender = false
		return
	}
	c.pool.CopyFramesInto(c.frameBufs)
	Compose(c.canvas, c.tr, c.buildScene(now, c.frameBufs))
	if c.hw.ActiveVT() != "tty8" {
		c.needRender = false
		return
	}
	if err := c.fb.Flush(c.canvas); err != nil {
		slog.Debug("framebuffer flush failed", "error", err)
	}
	c.lastRender = now
	c.needRender = false
}

// Command is the entrypoint for the jiris-display binary (symlinked to jirisd).
func Command(ctx context.Context, _ []string) int {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	socketPath := os.Getenv("JIRIS_DISPLAY_SOCKET")
	if socketPath == "" {
		socketPath = DefaultDisplaySocket
	}
	hw := NewLinuxHardware(LinuxConfig{
		FBPath:          os.Getenv("JIRIS_DISPLAY_FB"),
		TTYPath:         os.Getenv("JIRIS_DISPLAY_TTY"),
		TTY1Path:        os.Getenv("JIRIS_DISPLAY_TTY1"),
		ActiveVTPath:    os.Getenv("JIRIS_DISPLAY_ACTIVE_VT"),
		KernelErrorPath: os.Getenv("JIRIS_KERNEL_ERROR"),
		SysRoot:         os.Getenv("JIRIS_SYS_ROOT"),
	})
	defer hw.Close()

	client := NewClient(socketPath)
	ctrl, err := NewController(hw, JailedFFmpegDecoder(client), ControllerOptions{})
	if err != nil {
		slog.Error("jiris-display init failed", "error", err)
		return 1
	}

	events := make(chan ServerEvent, 16)
	go client.Subscribe(ctx, events)

	keys := make(chan KeyEvent, 32)
	if err := hw.StartKeyReader(ctx, keys); err != nil {
		// Headless/container environments without tty8 still stay alive cleanly.
		slog.Debug("keyboard reader unavailable on tty8", "error", err)
	}

	if err := ctrl.Run(ctx, events, keys); err != nil {
		slog.Error("jiris-display stopped with error", "error", err)
		return 1
	}
	return 0
}
