//go:build linux

package display

import (
	"image"
	"testing"
)

func TestFlushBandedAbortsMidFlushOnVTSwitch(t *testing.T) {
	const w, h = 16, 200
	canvas := NewCanvas(w, h)
	canvas.FillRect(image.Rect(0, 0, w, h), ColorPrimary)

	info := FBInfo{
		Width:      w,
		Height:     h,
		LineLength: w * 4,
		Format:     StandardBGR0,
	}
	dst := make([]byte, info.LineLength*h)
	for i := range dst {
		dst[i] = 0x55 // sentinel representing tty1 console contents
	}

	// Simulate Ctrl+Alt+F1 happening after 2 bands (128 rows) have flushed.
	checks := 0
	isActive := func() bool {
		checks++
		return checks <= 2
	}
	if err := flushBanded(canvas, dst, info, h, fbFlushBandRows, isActive, nil); err != nil {
		t.Fatalf("flushBanded: %v", err)
	}
	if checks != 3 {
		t.Fatalf("expected 3 active-VT checks (2 flushed + 1 abort), got %d", checks)
	}
	// Rows 0..127 should have been flushed to white (#FFFFFF -> FF FF FF 00).
	for y := range 128 {
		off := y * info.LineLength
		if dst[off] != 0xFF || dst[off+1] != 0xFF || dst[off+2] != 0xFF {
			t.Fatalf("row %d not flushed before abort: %x", y, dst[off:off+4])
		}
	}
	// Rows 128..199 MUST remain untouched (sentinel 0x55) after abort!
	for y := 128; y < h; y++ {
		off := y * info.LineLength
		if dst[off] != 0x55 || dst[off+1] != 0x55 || dst[off+2] != 0x55 {
			t.Fatalf("row %d overwritten after VT switch abort: %x", y, dst[off:off+4])
		}
	}
}
