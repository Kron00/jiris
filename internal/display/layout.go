// Package display implements the local framebuffer camera wall (jiris-display).
package display

import (
	"image"
	"math"
)

// Color is an opaque sRGB color.
type Color struct {
	R, G, B uint8
}

// Palette from the local camera wall specification.
var (
	ColorBlack     = Color{0x00, 0x00, 0x00} // canvas, gutter, footer, glyph outline
	ColorSurface   = Color{0x16, 0x16, 0x16} // connecting / offline tile surface
	ColorPrimary   = Color{0xFF, 0xFF, 0xFF} // camera name, focus stroke
	ColorSecondary = Color{0xA3, 0xA3, 0xA3} // key hint, offline status text
	ColorOrange    = Color{0xF4, 0x51, 0x19} // offline status dot only
)

// Scale computes P(v) = round(v * H / 1080).
func Scale(v, height int) int {
	if height <= 0 {
		return 0
	}
	return int(math.Round(float64(v) * float64(height) / 1080.0))
}

// Metrics holds height-scaled layout and typography measurements for a screen.
type Metrics struct {
	Width          int
	Height         int
	Gutter         int
	FooterHeight   int
	Inset          int
	NameFontSize   int
	HintFontSize   int
	NameLineHeight int
	HintLineHeight int
	DotDiameter    int
	DotGap         int
	OfflineVGap    int
	TilePadX       int
	FooterGap      int
	OutlinePx      int
}

// ComputeMetrics returns scaled UI measurements for a W x H framebuffer.
func ComputeMetrics(w, h int) Metrics {
	nameSize := max(18, Scale(24, h))
	hintSize := max(14, Scale(18, h))
	return Metrics{
		Width:          w,
		Height:         h,
		Gutter:         max(2, Scale(2, h)),
		FooterHeight:   Scale(56, h),
		Inset:          Scale(28, h),
		NameFontSize:   nameSize,
		HintFontSize:   hintSize,
		NameLineHeight: int(math.Ceil(float64(nameSize) * 1.25)),
		HintLineHeight: int(math.Ceil(float64(hintSize) * 1.25)),
		DotDiameter:    max(2, Scale(8, h)),
		DotGap:         Scale(8, h),
		OfflineVGap:    Scale(8, h),
		TilePadX:       Scale(16, h),
		FooterGap:      Scale(32, h),
		OutlinePx:      max(1, Scale(2, h)),
	}
}

// GridCols returns the (cols, rows) grid dimensions for n cameras on W x H.
func GridCols(n, w, h int) (cols, rows int) {
	if n <= 0 || w <= 0 || h <= 0 {
		return 0, 0
	}
	wide := float64(w)/float64(h) >= 1.70
	switch {
	case n == 1:
		cols = 1
	case n == 2 && !wide:
		cols = 1
	case n <= 4:
		cols = 2
	case n <= 6 && !wide:
		cols = 2
	default:
		cols = int(math.Ceil(math.Sqrt(float64(n))))
	}
	rows = (n + cols - 1) / cols
	return cols, rows
}

// GridLayout is the computed geometry of the camera wall.
type GridLayout struct {
	Cols     int
	Rows     int
	Gutter   int
	Viewport image.Rectangle
	Footer   image.Rectangle
	Tiles    []image.Rectangle
}

// ComputeGrid calculates exact tile rectangles for n cameras on a W x H screen.
// When n == 1, the single camera fills (0, 0, W, H) directly with no grid footer.
// For n >= 2, tile aspect ratio is constrained to [1.50, 2.10], incomplete final
// rows are centered horizontally, and every rectangle stays within [0, W) x [0, V).
func ComputeGrid(n, w, h int, footerVisible bool) GridLayout {
	if n <= 0 || w <= 0 || h <= 0 {
		return GridLayout{}
	}
	m := ComputeMetrics(w, h)
	if n == 1 {
		full := image.Rect(0, 0, w, h)
		return GridLayout{
			Cols:     1,
			Rows:     1,
			Gutter:   m.Gutter,
			Viewport: full,
			Tiles:    []image.Rectangle{full},
		}
	}

	g := m.Gutter
	v := h
	var footer image.Rectangle
	if footerVisible && m.FooterHeight > 0 && m.FooterHeight < h {
		v = h - m.FooterHeight
		footer = image.Rect(0, v, w, h)
	}
	viewport := image.Rect(0, 0, w, v)

	cols, rows := GridCols(n, w, h)
	if (cols-1)*g >= w || (rows-1)*g >= v {
		g = 0
	}
	xAvail := w - (cols-1)*g
	yAvail := v - (rows-1)*g

	a := min(xAvail, int(math.Floor(float64(yAvail)*float64(cols)*2.10/float64(rows))))
	b := min(yAvail, int(math.Floor(float64(xAvail)*float64(rows)/(1.50*float64(cols)))))
	a = max(min(cols, xAvail), min(xAvail, a))
	b = max(min(rows, yAvail), min(yAvail, b))

	wallW := a + (cols-1)*g
	wallH := b + (rows-1)*g
	originX := (w - wallW) / 2
	originY := (v - wallH) / 2

	left := func(c int) int { return c*a/cols + c*g }
	right := func(c int) int { return (c+1)*a/cols + c*g }
	top := func(r int) int { return r*b/rows + r*g }
	bottom := func(r int) int { return (r+1)*b/rows + r*g }

	tiles := make([]image.Rectangle, n)
	for i := range n {
		r, c := i/cols, i%cols
		shiftX := 0
		if r == rows-1 {
			k := n - (rows-1)*cols
			if k < cols {
				shiftX = (wallW - right(k-1)) / 2
			}
		}
		tiles[i] = image.Rect(
			originX+shiftX+left(c),
			originY+top(r),
			originX+shiftX+right(c),
			originY+bottom(r),
		)
	}

	return GridLayout{
		Cols:     cols,
		Rows:     rows,
		Gutter:   g,
		Viewport: viewport,
		Footer:   footer,
		Tiles:    tiles,
	}
}
