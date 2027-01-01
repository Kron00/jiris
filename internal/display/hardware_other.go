//go:build !linux

package display

import (
	"context"
	"errors"
	"time"
)

// LinuxConfig holds device path overrides (unused on non-Linux).
type LinuxConfig struct {
	FBPath          string
	TTYPath         string
	TTY1Path        string
	ActiveVTPath    string
	KernelErrorPath string
	SysRoot         string
}

// LinuxHardware is a stub on non-Linux platforms.
type LinuxHardware struct{}

func NewLinuxHardware(LinuxConfig) *LinuxHardware                  { return &LinuxHardware{} }
func (*LinuxHardware) OpenFB() (Framebuffer, error)                { return nil, ErrNoFramebuffer }
func (*LinuxHardware) ActiveVT() string                            { return "tty1" }
func (*LinuxHardware) SwitchVT(int) error                          { return errors.New("unsupported platform") }
func (*LinuxHardware) PrepareWallVT()                              {}
func (*LinuxHardware) RestoreVT()                                  {}
func (*LinuxHardware) StartKeyReader(context.Context, chan<- KeyEvent) error { return nil }
func (*LinuxHardware) StatTTY1() (TTYStat, error)                  { return TTYStat{}, errors.New("unsupported platform") }
func (*LinuxHardware) DisplayConnected() bool                      { return false }
func (*LinuxHardware) KernelWarning() bool                         { return false }
func (*LinuxHardware) Notify(string)                               {}
func (*LinuxHardware) WatchdogInterval() time.Duration             { return 0 }
func (*LinuxHardware) Close() error                                { return nil }
