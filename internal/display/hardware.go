package display

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrNoFramebuffer indicates that /dev/fb0 does not exist on this kernel.
var ErrNoFramebuffer = errors.New("framebuffer /dev/fb0 does not exist")

// TTYStat holds owner UID and last-read access time of /dev/tty1.
type TTYStat struct {
	UID   uint32
	Atime time.Time
}

// Framebuffer abstracts /dev/fb0 so rendering, blanking, and hot-plug can be tested cleanly.
type Framebuffer interface {
	Info() FBInfo
	Flush(canvas *Canvas) error
	ClearBlack() error
	Blank(powerdown bool) error
	// CheckChanged re-reads screeninfo and reports whether resolution/stride/format changed.
	CheckChanged() (bool, error)
	Close() error
}

// Hardware abstracts all OS/console/DRM/watchdog operations for jiris-display.
type Hardware interface {
	// OpenFB opens /dev/fb0. Returns ErrNoFramebuffer if the device does not exist.
	OpenFB() (Framebuffer, error)
	// ActiveVT returns the active console name from /sys/class/tty/tty0/active (e.g. "tty1", "tty8").
	ActiveVT() string
	// SwitchVT switches active VT to num (e.g. 1 or 8) in TEXT MODE (never KD_GRAPHICS/VT_PROCESS).
	SwitchVT(num int) error
	// PrepareWallVT clears tty8 text and hides the cursor (\x1b[2J\x1b[H\x1b[?25l).
	PrepareWallVT()
	// RestoreVT restores cursor visibility and original termios on exit.
	RestoreVT()
	// StartKeyReader starts non-canonical no-echo reading on tty8 and sends parsed KeyEvents to out.
	StartKeyReader(ctx context.Context, out chan<- KeyEvent) error
	// StatTTY1 returns /dev/tty1's owner UID and atime for 5-minute idle auto-return.
	StatTTY1() (TTYStat, error)
	// DisplayConnected reports whether a usable display is connected (respecting laptop lid state).
	DisplayConnected() bool
	// KernelWarning reports whether /run/jiris-kernel-error exists.
	KernelWarning() bool
	// Notify sends an sd_notify message ("READY=1", "WATCHDOG=1", "STOPPING=1").
	Notify(state string)
	// WatchdogInterval returns the heartbeat period (0 if WatchdogSec is not configured).
	WatchdogInterval() time.Duration
	// Close releases open TTY resources.
	Close() error
}

// ConnectorStatus describes one DRM display connector read from sysfs.
type ConnectorStatus struct {
	Name      string // e.g. "card0-HDMI-A-1", "card0-eDP-1"
	Connected bool
}

// IsInternalConnector reports whether a DRM connector name is a built-in laptop panel.
func IsInternalConnector(name string) bool {
	// Strip "card<N>-" prefix.
	if _, rest, ok := strings.Cut(name, "-"); ok {
		name = rest
	}
	return strings.HasPrefix(name, "eDP-") ||
		strings.HasPrefix(name, "LVDS-") ||
		strings.HasPrefix(name, "DSI-")
}

// EvaluateDisplayConnected determines whether a usable monitor is attached given
// DRM connector statuses and whether a laptop lid is closed.
func EvaluateDisplayConnected(connectors []ConnectorStatus, lidClosed bool, fbExists bool) bool {
	if len(connectors) == 0 {
		// No DRM sysfs connectors (e.g. legacy efifb/vesafb): fall back to /dev/fb0 presence.
		return fbExists && !lidClosed
	}
	anyConnected := false
	externalConnected := false
	for _, c := range connectors {
		if !c.Connected {
			continue
		}
		anyConnected = true
		if !IsInternalConnector(c.Name) {
			externalConnected = true
		}
	}
	if !anyConnected {
		return false
	}
	if lidClosed {
		return externalConnected
	}
	return true
}

// ProbeDisplayConnected inspects sysfs DRM connectors and ACPI lid state under root (usually "/").
func ProbeDisplayConnected(root, fbPath string) bool {
	pattern := filepath.Join(root, "sys/class/drm/card*-*/status")
	matches, _ := filepath.Glob(pattern)
	connectors := make([]ConnectorStatus, 0, len(matches))
	for _, p := range matches {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		status := strings.TrimSpace(string(data))
		name := filepath.Base(filepath.Dir(p))
		connectors = append(connectors, ConnectorStatus{
			Name:      name,
			Connected: status == "connected",
		})
	}

	lidClosed := false
	lidMatches, _ := filepath.Glob(filepath.Join(root, "proc/acpi/button/lid/*/state"))
	for _, p := range lidMatches {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if strings.Contains(strings.ToLower(string(data)), "closed") {
			lidClosed = true
			break
		}
	}

	_, fbErr := os.Stat(fbPath)
	return EvaluateDisplayConnected(connectors, lidClosed, fbErr == nil)
}
