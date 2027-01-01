package display

import (
	"context"
	"time"
)

// KeyKind identifies a normalized keyboard input on tty8.
type KeyKind int

const (
	KeyNone KeyKind = iota
	KeyDigit
	KeyLeft
	KeyRight
	KeyEnter
	KeyGrid
	KeyEscape
	KeyLogin
	KeyOther // any other keypress (still wakes a sleeping display)
)

// KeyEvent is one parsed keypress from tty8.
type KeyEvent struct {
	Kind  KeyKind
	Digit int // 1..9 when Kind == KeyDigit
}

// ParseKeys reads raw bytes from byteCh (produced by a non-blocking / poll tty reader)
// and emits normalized KeyEvents on out until ctx is done or byteCh closes.
// Bare Esc is distinguished from CSI/SS3 arrow escape sequences using escTimeout (default 50ms).
func ParseKeys(ctx context.Context, byteCh <-chan byte, out chan<- KeyEvent, escTimeout time.Duration) {
	if escTimeout <= 0 {
		escTimeout = 50 * time.Millisecond
	}
	emit := func(ev KeyEvent) bool {
		select {
		case out <- ev:
			return true
		case <-ctx.Done():
			return false
		}
	}
	readWithTimeout := func(d time.Duration) (byte, bool) {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case b, ok := <-byteCh:
			return b, ok
		case <-timer.C:
			return 0, false
		case <-ctx.Done():
			return 0, false
		}
	}

	for {
		var b byte
		var ok bool
		select {
		case b, ok = <-byteCh:
			if !ok {
				return
			}
		case <-ctx.Done():
			return
		}

		switch {
		case b >= '1' && b <= '9':
			if !emit(KeyEvent{Kind: KeyDigit, Digit: int(b - '0')}) {
				return
			}
		case b == '0' || b == 'g' || b == 'G':
			if !emit(KeyEvent{Kind: KeyGrid}) {
				return
			}
		case b == '\r' || b == '\n':
			if !emit(KeyEvent{Kind: KeyEnter}) {
				return
			}
		case b == 'l' || b == 'L':
			if !emit(KeyEvent{Kind: KeyLogin}) {
				return
			}
		case b == 0x1b:
			// Disambiguate bare Esc vs ANSI CSI/SS3 sequences (e.g. \x1b[C, \x1b[D, \x1bOC, \x1bOD).
			next, got := readWithTimeout(escTimeout)
			if !got {
				if ctx.Err() != nil {
					return
				}
				if !emit(KeyEvent{Kind: KeyEscape}) {
					return
				}
				continue
			}
			if next != '[' && next != 'O' {
				if !emit(KeyEvent{Kind: KeyOther}) {
					return
				}
				continue
			}
			// Drain CSI parameter/intermediate bytes until final byte in [0x40, 0x7e].
			var final byte
			for range 16 {
				c, ok := readWithTimeout(escTimeout)
				if !ok {
					break
				}
				if c >= 0x40 && c <= 0x7e {
					final = c
					break
				}
			}
			switch final {
			case 'C':
				if !emit(KeyEvent{Kind: KeyRight}) {
					return
				}
			case 'D':
				if !emit(KeyEvent{Kind: KeyLeft}) {
					return
				}
			default:
				if !emit(KeyEvent{Kind: KeyOther}) {
					return
				}
			}
		default:
			if !emit(KeyEvent{Kind: KeyOther}) {
				return
			}
		}
	}
}
