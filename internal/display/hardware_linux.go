//go:build linux

package display

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	fbiogetVScreenInfo = 0x4600
	fbiogetFScreenInfo = 0x4602
	fbioblank          = 0x4611
	fbBlankUnblank     = 0
	fbBlankPowerdown   = 4

	vtActivate = 0x5606
)

func ioctlPtr(fd int, req uintptr, p unsafe.Pointer) error {
	_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, uintptr(p))
	if e != 0 {
		return e
	}
	return nil
}

func ioctlInt(fd int, req, arg uintptr) error {
	_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, arg)
	if e != 0 {
		return e
	}
	return nil
}

// LinuxConfig overrides device and sysfs paths for tests.
type LinuxConfig struct {
	FBPath          string // default /dev/fb0
	TTYPath         string // default /dev/tty8
	TTY1Path        string // default /dev/tty1
	ActiveVTPath    string // default /sys/class/tty/tty0/active
	KernelErrorPath string // default /run/jiris-kernel-error
	SysRoot         string // default /
}

func (c LinuxConfig) withDefaults() LinuxConfig {
	if c.FBPath == "" {
		c.FBPath = "/dev/fb0"
	}
	if c.TTYPath == "" {
		c.TTYPath = "/dev/tty8"
	}
	if c.TTY1Path == "" {
		c.TTY1Path = "/dev/tty1"
	}
	if c.ActiveVTPath == "" {
		c.ActiveVTPath = "/sys/class/tty/tty0/active"
	}
	if c.KernelErrorPath == "" {
		c.KernelErrorPath = "/run/jiris-kernel-error"
	}
	if c.SysRoot == "" {
		c.SysRoot = "/"
	}
	return c
}

// LinuxHardware implements Hardware using Linux /dev/fb0, text-mode /dev/tty8, sysfs, and sd_notify.
type LinuxHardware struct {
	cfg LinuxConfig

	mu           sync.Mutex
	ttyFD        int
	ttyOwned     bool
	savedTermios *unix.Termios
	readerWG     sync.WaitGroup
}

// NewLinuxHardware opens (or adopts fd 0 from systemd TTYPath=/dev/tty8) the wall TTY in text mode.
func NewLinuxHardware(cfg LinuxConfig) *LinuxHardware {
	h := &LinuxHardware{
		cfg:   cfg.withDefaults(),
		ttyFD: -1,
	}
	// If systemd attached /dev/tty8 to stdin via StandardInput=tty + TTYPath=/dev/tty8,
	// dup fd 0 with O_CLOEXEC so DynamicUser=yes can read keys, hide cursor, and call
	// VT_ACTIVATE without needing file ownership of /dev/tty8 and without leaking to ffmpeg.
	// Only adopt fd 0 if it refers to the same character device as TTYPath (never hijack an SSH pty).
	if isSameTTY(0, h.cfg.TTYPath) {
		if dupFD, err := unix.FcntlInt(0, unix.F_DUPFD_CLOEXEC, 3); err == nil {
			h.ttyFD = dupFD
			h.ttyOwned = true
			return h
		}
	}
	if fd, err := unix.Open(h.cfg.TTYPath, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0); err == nil {
		h.ttyFD = fd
		h.ttyOwned = true
	}
	return h
}

func isSameTTY(fd int, path string) bool {
	if _, err := unix.IoctlGetTermios(fd, unix.TCGETS); err != nil {
		return false
	}
	var fdSt, pathSt unix.Stat_t
	if err := unix.Fstat(fd, &fdSt); err != nil {
		return false
	}
	if err := unix.Stat(path, &pathSt); err != nil {
		return false
	}
	return fdSt.Mode&unix.S_IFMT == unix.S_IFCHR &&
		pathSt.Mode&unix.S_IFMT == unix.S_IFCHR &&
		fdSt.Rdev == pathSt.Rdev
}

func (h *LinuxHardware) OpenFB() (Framebuffer, error) {
	f, err := os.OpenFile(h.cfg.FBPath, os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoFramebuffer
		}
		return nil, err
	}
	info, err := readFBInfo(int(f.Fd()))
	if err != nil {
		f.Close()
		return nil, err
	}
	mapLen := info.SmemLen
	if need := info.LineLength * (info.YOffset + info.Height); need > mapLen {
		mapLen = need
	}
	if mapLen <= 0 {
		f.Close()
		return nil, fmt.Errorf("invalid framebuffer length %d", mapLen)
	}
	var mapped []byte
	if m, err := unix.Mmap(int(f.Fd()), 0, mapLen, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED); err == nil {
		mapped = m
	}
	return &linuxFB{
		file:         f,
		info:         info,
		mapped:       mapped,
		isWallActive: func() bool { return h.ActiveVT() == "tty8" },
	}, nil
}

func readFBInfo(fd int) (FBInfo, error) {
	var v [160]byte
	if err := ioctlPtr(fd, fbiogetVScreenInfo, unsafe.Pointer(&v[0])); err != nil {
		return FBInfo{}, fmt.Errorf("FBIOGET_VSCREENINFO: %w", err)
	}
	var fix [80]byte
	if err := ioctlPtr(fd, fbiogetFScreenInfo, unsafe.Pointer(&fix[0])); err != nil {
		return FBInfo{}, fmt.Errorf("FBIOGET_FSCREENINFO: %w", err)
	}
	u32 := func(b []byte, off int) uint32 { return binary.LittleEndian.Uint32(b[off : off+4]) }
	info := FBInfo{
		Width:      int(u32(v[:], 0)),
		Height:     int(u32(v[:], 4)),
		XOffset:    int(u32(v[:], 16)),
		YOffset:    int(u32(v[:], 20)),
		SmemLen:    int(u32(fix[:], 24)),
		LineLength: int(u32(fix[:], 48)),
		Format: PixelFormat{
			BitsPerPixel: u32(v[:], 24),
			RedOffset:    u32(v[:], 32),
			RedLength:    u32(v[:], 36),
			GreenOffset:  u32(v[:], 44),
			GreenLength:  u32(v[:], 48),
			BlueOffset:   u32(v[:], 56),
			BlueLength:   u32(v[:], 60),
		},
	}
	if info.Width <= 0 || info.Height <= 0 || info.LineLength <= 0 {
		return FBInfo{}, fmt.Errorf("invalid framebuffer info %+v", info)
	}
	return info, nil
}

const fbFlushBandRows = 64

type linuxFB struct {
	mu           sync.Mutex
	file         *os.File
	info         FBInfo
	mapped       []byte
	buf          []byte // fallback buffer when mmap is unavailable
	isWallActive func() bool
}

func (fb *linuxFB) Info() FBInfo {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	return fb.info
}

// Flush writes the composed canvas to /dev/fb0 in horizontal bands, checking that tty8
// is still active before each band so a mid-flush Ctrl+Alt+F1 aborts cleanly.
func (fb *linuxFB) Flush(canvas *Canvas) error {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.file == nil {
		return os.ErrClosed
	}
	copyH := min(canvas.Height, fb.info.Height)
	if fb.mapped != nil {
		return flushBanded(canvas, fb.mapped, fb.info, copyH, fbFlushBandRows, fb.isWallActive, nil)
	}
	need := fb.info.LineLength * (fb.info.YOffset + fb.info.Height)
	if len(fb.buf) != need {
		fb.buf = make([]byte, need)
	}
	return flushBanded(canvas, fb.buf, fb.info, copyH, fbFlushBandRows, fb.isWallActive, func(y0, y1 int) error {
		off := (fb.info.YOffset + y0) * fb.info.LineLength
		end := (fb.info.YOffset + y1) * fb.info.LineLength
		if off < 0 || end > len(fb.buf) || off >= end {
			return nil
		}
		_, err := fb.file.WriteAt(fb.buf[off:end], int64(off))
		return err
	})
}

func flushBanded(canvas *Canvas, dst []byte, info FBInfo, copyH, bandRows int, isWallActive func() bool, commit func(y0, y1 int) error) error {
	if bandRows <= 0 {
		bandRows = fbFlushBandRows
	}
	for y0 := 0; y0 < copyH; y0 += bandRows {
		if isWallActive != nil && !isWallActive() {
			return nil
		}
		y1 := min(copyH, y0+bandRows)
		if err := canvas.WriteRowsToFramebuffer(dst, info, y0, y1); err != nil {
			return err
		}
		if commit != nil {
			if err := commit(y0, y1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (fb *linuxFB) ClearBlack() error {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.file == nil {
		return os.ErrClosed
	}
	if fb.mapped != nil {
		clear(fb.mapped)
		return nil
	}
	need := fb.info.LineLength * (fb.info.YOffset + fb.info.Height)
	if len(fb.buf) != need {
		fb.buf = make([]byte, need)
	} else {
		clear(fb.buf)
	}
	_, err := fb.file.WriteAt(fb.buf, 0)
	return err
}

func (fb *linuxFB) Blank(powerdown bool) error {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.file == nil {
		return os.ErrClosed
	}
	arg := uintptr(fbBlankUnblank)
	if powerdown {
		arg = uintptr(fbBlankPowerdown)
	}
	return ioctlInt(int(fb.file.Fd()), fbioblank, arg)
}

func (fb *linuxFB) CheckChanged() (bool, error) {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.file == nil {
		return false, os.ErrClosed
	}
	next, err := readFBInfo(int(fb.file.Fd()))
	if err != nil {
		return false, err
	}
	return next != fb.info, nil
}

func (fb *linuxFB) Close() error {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	var err error
	if fb.mapped != nil {
		err = unix.Munmap(fb.mapped)
		fb.mapped = nil
	}
	if fb.file != nil {
		err = errors.Join(err, fb.file.Close())
		fb.file = nil
	}
	return err
}

func (h *LinuxHardware) ActiveVT() string {
	data, err := os.ReadFile(h.cfg.ActiveVTPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (h *LinuxHardware) SwitchVT(num int) error {
	h.mu.Lock()
	fd := h.ttyFD
	h.mu.Unlock()
	if fd < 0 {
		return errors.New("tty8 not open")
	}
	return ioctlInt(fd, vtActivate, uintptr(num))
}

func (h *LinuxHardware) PrepareWallVT() {
	h.mu.Lock()
	fd := h.ttyFD
	h.mu.Unlock()
	if fd >= 0 {
		// Clear tty8 text and hide text cursor; tty8 strictly remains in TEXT MODE.
		_, _ = unix.Write(fd, []byte("\x1b[2J\x1b[H\x1b[?25l"))
	}
}

func (h *LinuxHardware) RestoreVT() {
	h.mu.Lock()
	fd := h.ttyFD
	saved := h.savedTermios
	h.savedTermios = nil
	h.mu.Unlock()
	if fd >= 0 {
		_, _ = unix.Write(fd, []byte("\x1b[?25h"))
		if saved != nil {
			_ = unix.IoctlSetTermios(fd, unix.TCSETS, saved)
		}
	}
}

func (h *LinuxHardware) StartKeyReader(ctx context.Context, out chan<- KeyEvent) error {
	h.mu.Lock()
	fd := h.ttyFD
	if fd < 0 {
		h.mu.Unlock()
		return errors.New("tty8 not open")
	}
	orig, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		h.mu.Unlock()
		return fmt.Errorf("TCGETS: %w", err)
	}
	if h.savedTermios == nil {
		cp := *orig
		h.savedTermios = &cp
	}
	raw := *orig
	// Non-canonical, no-echo, ignore Ctrl-C/Ctrl-Z on tty8 (kernel Ctrl+Alt+Fn stays active).
	raw.Lflag &^= unix.ICANON | unix.ECHO | unix.ECHOE | unix.ECHOK | unix.ECHONL | unix.IEXTEN | unix.ISIG
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &raw); err != nil {
		h.mu.Unlock()
		return fmt.Errorf("TCSETS: %w", err)
	}
	h.mu.Unlock()

	byteCh := make(chan byte, 64)
	h.readerWG.Add(2)
	go func() {
		defer h.readerWG.Done()
		ParseKeys(ctx, byteCh, out, 50*time.Millisecond)
	}()
	go func() {
		defer h.readerWG.Done()
		defer close(byteCh)
		var buf [32]byte
		pfds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		for ctx.Err() == nil {
			n, err := unix.Poll(pfds, 100)
			if err != nil {
				if errors.Is(err, unix.EINTR) {
					continue
				}
				return
			}
			if n == 0 || pfds[0].Revents&unix.POLLIN == 0 {
				continue
			}
			nr, err := unix.Read(fd, buf[:])
			if err != nil {
				if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
					continue
				}
				return
			}
			for _, b := range buf[:nr] {
				select {
				case byteCh <- b:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return nil
}

func (h *LinuxHardware) StatTTY1() (TTYStat, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(h.cfg.TTY1Path, &st); err != nil {
		return TTYStat{}, err
	}
	return TTYStat{
		UID:   st.Uid,
		Atime: time.Unix(st.Atim.Sec, st.Atim.Nsec),
	}, nil
}

func (h *LinuxHardware) DisplayConnected() bool {
	return ProbeDisplayConnected(h.cfg.SysRoot, h.cfg.FBPath)
}

func (h *LinuxHardware) KernelWarning() bool {
	_, err := os.Stat(h.cfg.KernelErrorPath)
	return err == nil
}

func (h *LinuxHardware) Notify(state string) {
	addr := os.Getenv("NOTIFY_SOCKET")
	if addr == "" {
		return
	}
	if strings.HasPrefix(addr, "@") {
		addr = "\x00" + addr[1:]
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: addr, Net: "unixgram"})
	if err != nil {
		return
	}
	defer conn.Close()
	_, _ = conn.Write([]byte(state))
}

func (h *LinuxHardware) WatchdogInterval() time.Duration {
	raw := os.Getenv("WATCHDOG_USEC")
	if raw == "" {
		return 0
	}
	usec, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || usec <= 0 {
		return 0
	}
	d := time.Duration(usec) * time.Microsecond / 3
	return max(500*time.Millisecond, min(d, 5*time.Second))
}

func (h *LinuxHardware) Close() error {
	h.readerWG.Wait()
	h.RestoreVT()
	h.mu.Lock()
	fd := h.ttyFD
	owned := h.ttyOwned
	h.ttyFD = -1
	h.ttyOwned = false
	h.mu.Unlock()
	if fd >= 0 && owned {
		return unix.Close(fd)
	}
	return nil
}
