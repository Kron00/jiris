package display

import (
	"encoding/binary"
	"fmt"
	"image"
	"math"
)

// PixelFormat describes the target framebuffer bit layout from fb_var_screeninfo.
type PixelFormat struct {
	BitsPerPixel uint32
	RedOffset    uint32
	RedLength    uint32
	GreenOffset  uint32
	GreenLength  uint32
	BlueOffset   uint32
	BlueLength   uint32
}

// StandardBGR0 is the standard 32-bit little-endian Linux framebuffer format (B, G, R, 0).
var StandardBGR0 = PixelFormat{
	BitsPerPixel: 32,
	RedOffset:    16,
	RedLength:    8,
	GreenOffset:  8,
	GreenLength:  8,
	BlueOffset:   0,
	BlueLength:   8,
}

// IsBGR0 reports whether f matches native 32bpp little-endian BGR0.
func (f PixelFormat) IsBGR0() bool {
	return f.BitsPerPixel == 32 &&
		f.RedOffset == 16 && f.RedLength == 8 &&
		f.GreenOffset == 8 && f.GreenLength == 8 &&
		f.BlueOffset == 0 && f.BlueLength == 8
}

// BytesPerPixel returns the whole-byte pixel stride.
func (f PixelFormat) BytesPerPixel() int {
	return int((f.BitsPerPixel + 7) / 8)
}

// Encode packs an 8-bit sRGB color into a framebuffer pixel word.
func (f PixelFormat) Encode(r, g, b uint8) uint32 {
	scale := func(v uint8, length uint32) uint32 {
		if length == 0 {
			return 0
		}
		if length >= 8 {
			return uint32(v) << (length - 8)
		}
		return uint32(v) >> (8 - length)
	}
	return (scale(r, f.RedLength) << f.RedOffset) |
		(scale(g, f.GreenLength) << f.GreenOffset) |
		(scale(b, f.BlueLength) << f.BlueOffset)
}

// FBInfo describes the geometry and pixel encoding of a Linux framebuffer.
type FBInfo struct {
	Width      int
	Height     int
	XOffset    int
	YOffset    int
	LineLength int
	SmemLen    int
	Format     PixelFormat
}

// Canvas is an offscreen 32-bit BGR0 framebuffer composed in RAM before writing to /dev/fb0.
type Canvas struct {
	Width  int
	Height int
	Stride int // Width * 4
	Pix    []byte
}

// NewCanvas allocates an offscreen W x H BGR0 canvas.
func NewCanvas(w, h int) *Canvas {
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	stride := w * 4
	return &Canvas{
		Width:  w,
		Height: h,
		Stride: stride,
		Pix:    make([]byte, stride*h),
	}
}

// Resize ensures the canvas matches w x h, reusing backing memory when possible.
func (c *Canvas) Resize(w, h int) {
	if c.Width == w && c.Height == h && len(c.Pix) == w*4*h {
		return
	}
	c.Width, c.Height, c.Stride = w, h, w*4
	need := c.Stride * c.Height
	if cap(c.Pix) >= need {
		c.Pix = c.Pix[:need]
	} else {
		c.Pix = make([]byte, need)
	}
}

// Bounds returns the canvas bounds rectangle.
func (c *Canvas) Bounds() image.Rectangle { return image.Rect(0, 0, c.Width, c.Height) }

// Pixel returns the RGB color at (x, y) for inspection in tests.
func (c *Canvas) Pixel(x, y int) Color {
	if x < 0 || x >= c.Width || y < 0 || y >= c.Height {
		return ColorBlack
	}
	off := y*c.Stride + x*4
	return Color{R: c.Pix[off+2], G: c.Pix[off+1], B: c.Pix[off+0]}
}

// Clear fills the entire canvas with col.
func (c *Canvas) Clear(col Color) {
	if col == ColorBlack {
		clear(c.Pix)
		return
	}
	c.FillRect(c.Bounds(), col)
}

// FillRect fills r (clipped to canvas bounds) with col.
func (c *Canvas) FillRect(r image.Rectangle, col Color) {
	r = r.Intersect(c.Bounds())
	if r.Empty() {
		return
	}
	w := r.Dx()
	row0 := r.Min.Y*c.Stride + r.Min.X*4
	for x := range w {
		off := row0 + x*4
		c.Pix[off+0] = col.B
		c.Pix[off+1] = col.G
		c.Pix[off+2] = col.R
		c.Pix[off+3] = 0
	}
	first := c.Pix[row0 : row0+w*4]
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		off := y*c.Stride + r.Min.X*4
		copy(c.Pix[off:off+w*4], first)
	}
}

// StrokeRectInside draws a square-cornered border of thickness px strictly inside r.
func (c *Canvas) StrokeRectInside(r image.Rectangle, thickness int, col Color) {
	if r.Empty() || thickness <= 0 {
		return
	}
	t := min(thickness, r.Dx(), r.Dy())
	c.FillRect(image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+t), col) // top
	c.FillRect(image.Rect(r.Min.X, r.Max.Y-t, r.Max.X, r.Max.Y), col) // bottom
	c.FillRect(image.Rect(r.Min.X, r.Min.Y+t, r.Min.X+t, r.Max.Y-t), col)
	c.FillRect(image.Rect(r.Max.X-t, r.Min.Y+t, r.Max.X, r.Max.Y-t), col)
}

// DrawCircle blends an antialiased filled circle centered at (cx, cy) with diameter d.
func (c *Canvas) DrawCircle(cx, cy, diameter float64, col Color) {
	if diameter <= 0 {
		return
	}
	radius := diameter / 2.0
	r2 := radius * radius
	minX := max(0, int(math.Floor(cx-radius-1)))
	maxX := min(c.Width-1, int(math.Ceil(cx+radius+1)))
	minY := max(0, int(math.Floor(cy-radius-1)))
	maxY := min(c.Height-1, int(math.Ceil(cy+radius+1)))

	// 4x4 subpixel supersampling for crisp small circles.
	const sub = 4
	const invSub = 1.0 / sub
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			hits := 0
			for sy := range sub {
				dy := (float64(y) + (float64(sy)+0.5)*invSub) - cy
				dy2 := dy * dy
				for sx := range sub {
					dx := (float64(x) + (float64(sx)+0.5)*invSub) - cx
					if dx*dx+dy2 <= r2 {
						hits++
					}
				}
			}
			if hits == 0 {
				continue
			}
			alpha := uint8((hits*255 + (sub*sub)/2) / (sub * sub))
			c.blendPixel(x, y, col, alpha)
		}
	}
}

func (c *Canvas) blendPixel(x, y int, col Color, alpha uint8) {
	if alpha == 0 {
		return
	}
	off := y*c.Stride + x*4
	if alpha == 255 {
		c.Pix[off+0] = col.B
		c.Pix[off+1] = col.G
		c.Pix[off+2] = col.R
		c.Pix[off+3] = 0
		return
	}
	a := uint32(alpha)
	inv := 255 - a
	c.Pix[off+0] = uint8((uint32(col.B)*a + uint32(c.Pix[off+0])*inv + 127) / 255)
	c.Pix[off+1] = uint8((uint32(col.G)*a + uint32(c.Pix[off+1])*inv + 127) / 255)
	c.Pix[off+2] = uint8((uint32(col.R)*a + uint32(c.Pix[off+2])*inv + 127) / 255)
	c.Pix[off+3] = 0
}

// BlitAlphaMask composites an alpha mask in col at top-left (dstX, dstY).
func (c *Canvas) BlitAlphaMask(dstX, dstY int, mask *image.Alpha, col Color) {
	if mask == nil {
		return
	}
	mb := mask.Bounds()
	w, h := mb.Dx(), mb.Dy()
	startX := max(0, -dstX)
	startY := max(0, -dstY)
	endX := min(w, c.Width-dstX)
	endY := min(h, c.Height-dstY)
	for sy := startY; sy < endY; sy++ {
		mRow := sy * mask.Stride
		cy := dstY + sy
		for sx := startX; sx < endX; sx++ {
			a := mask.Pix[mRow+sx]
			if a != 0 {
				c.blendPixel(dstX+sx, cy, col, a)
			}
		}
	}
}

// BlitVideoBGR0 fills dst with a BGR0 video frame using aspect-fill center-crop.
// When dimensions match (the steady-state path), it performs a direct row copy.
func (c *Canvas) BlitVideoBGR0(dst image.Rectangle, src []byte, srcW, srcH int) {
	dst = dst.Intersect(c.Bounds())
	if dst.Empty() || srcW <= 0 || srcH <= 0 || len(src) < srcW*srcH*4 {
		return
	}
	dw, dh := dst.Dx(), dst.Dy()
	srcStride := srcW * 4

	// Exact-size fast path: 1:1 row copy.
	if srcW == dw && srcH == dh {
		for y := range dh {
			sOff := y * srcStride
			dOff := (dst.Min.Y+y)*c.Stride + dst.Min.X*4
			copy(c.Pix[dOff:dOff+dw*4], src[sOff:sOff+dw*4])
		}
		return
	}

	// Aspect-fill center-crop mapping:
	// Choose scale = max(dw/srcW, dh/srcH) so the destination is completely filled
	// with zero black bars, cropping the excess dimension symmetrically.
	scaleX := float64(dw) / float64(srcW)
	scaleY := float64(dh) / float64(srcH)
	scale := max(scaleX, scaleY)

	// 1:1 center-crop fast path when scale == 1.0 (e.g. grid tile temporarily shortened by footer).
	if math.Abs(scale-1.0) < 1e-6 && srcW >= dw && srcH >= dh {
		cropX := (srcW - dw) / 2
		cropY := (srcH - dh) / 2
		for y := range dh {
			sOff := (cropY+y)*srcStride + cropX*4
			dOff := (dst.Min.Y+y)*c.Stride + dst.Min.X*4
			copy(c.Pix[dOff:dOff+dw*4], src[sOff:sOff+dw*4])
		}
		return
	}

	// General aspect-fill resample (used only during temporary footer when tile width changed).
	cropWf := float64(dw) / scale
	cropHf := float64(dh) / scale
	offXf := (float64(srcW) - cropWf) * 0.5
	offYf := (float64(srcH) - cropHf) * 0.5
	stepX := cropWf / float64(dw)
	stepY := cropHf / float64(dh)

	for y := range dh {
		sy := min(srcH-1, max(0, int(offYf+(float64(y)+0.5)*stepY)))
		sRow := sy * srcStride
		dRow := (dst.Min.Y+y)*c.Stride + dst.Min.X*4
		for x := range dw {
			sx := min(srcW-1, max(0, int(offXf+(float64(x)+0.5)*stepX)))
			sOff := sRow + sx*4
			dOff := dRow + x*4
			c.Pix[dOff+0] = src[sOff+0]
			c.Pix[dOff+1] = src[sOff+1]
			c.Pix[dOff+2] = src[sOff+2]
			c.Pix[dOff+3] = 0
		}
	}
}

// WriteToFramebuffer copies the fully composed offscreen frame into dst according to info.
// Honors line_length, xoffset, yoffset, bits_per_pixel, and RGB channel offsets.
func (c *Canvas) WriteToFramebuffer(dst []byte, info FBInfo) error {
	return c.WriteRowsToFramebuffer(dst, info, 0, min(c.Height, info.Height))
}

// WriteRowsToFramebuffer copies rows [startY, endY) of the offscreen frame into dst.
// Used for banded framebuffer flushes that re-verify ActiveVT() == "tty8" between bands.
func (c *Canvas) WriteRowsToFramebuffer(dst []byte, info FBInfo, startY, endY int) error {
	if info.Width <= 0 || info.Height <= 0 || info.LineLength <= 0 {
		return fmt.Errorf("invalid framebuffer geometry %dx%d line=%d", info.Width, info.Height, info.LineLength)
	}
	bpp := info.Format.BytesPerPixel()
	if bpp != 2 && bpp != 3 && bpp != 4 {
		return fmt.Errorf("unsupported framebuffer bits_per_pixel=%d", info.Format.BitsPerPixel)
	}
	copyW := min(c.Width, info.Width)
	copyH := min(c.Height, info.Height)
	startY = max(0, startY)
	endY = min(copyH, endY)
	if startY >= endY {
		return nil
	}

	if info.Format.IsBGR0() {
		rowBytes := copyW * 4
		for y := startY; y < endY; y++ {
			dstOff := (info.YOffset+y)*info.LineLength + info.XOffset*4
			if dstOff < 0 || dstOff+rowBytes > len(dst) {
				break
			}
			srcOff := y * c.Stride
			copy(dst[dstOff:dstOff+rowBytes], c.Pix[srcOff:srcOff+rowBytes])
		}
		return nil
	}

	for y := startY; y < endY; y++ {
		dstRow := (info.YOffset+y)*info.LineLength + info.XOffset*bpp
		if dstRow < 0 || dstRow+copyW*bpp > len(dst) {
			break
		}
		srcRow := y * c.Stride
		for x := range copyW {
			sOff := srcRow + x*4
			word := info.Format.Encode(c.Pix[sOff+2], c.Pix[sOff+1], c.Pix[sOff+0])
			dOff := dstRow + x*bpp
			switch bpp {
			case 4:
				binary.LittleEndian.PutUint32(dst[dOff:dOff+4], word)
			case 3:
				dst[dOff+0] = byte(word)
				dst[dOff+1] = byte(word >> 8)
				dst[dOff+2] = byte(word >> 16)
			case 2:
				binary.LittleEndian.PutUint16(dst[dOff:dOff+2], uint16(word))
			}
		}
	}
	return nil
}

// CameraRender holds the state and optional decoded BGR0 frame of one visible camera.
type CameraRender struct {
	ID     string
	Name   string
	Online bool
	Frame  []byte // latest BGR0 frame, or nil while connecting / offline
	FrameW int
	FrameH int
}

// Scene describes one complete frame to compose onto the framebuffer canvas.
type Scene struct {
	Cameras         []CameraRender
	SingleIndex     int  // -1 for grid mode (when len >= 2), or 0..len-1 for single-camera mode
	ControlsVisible bool // true while the 3,000 ms controls timer is active
	FocusIndex      int  // -1 for hint-only grid launch, or 0..len-1 for arrow-navigated tile
}

// Compose renders a complete frame into canvas in memory.
func Compose(canvas *Canvas, tr *TextRenderer, scene Scene) {
	w, h := canvas.Width, canvas.Height
	if w <= 0 || h <= 0 {
		return
	}
	canvas.Clear(ColorBlack)
	n := len(scene.Cameras)
	if n == 0 {
		return
	}

	m := ComputeMetrics(w, h)
	single := n == 1 || (scene.SingleIndex >= 0 && scene.SingleIndex < n)
	if single {
		idx := 0
		if scene.SingleIndex >= 0 && scene.SingleIndex < n {
			idx = scene.SingleIndex
		}
		full := image.Rect(0, 0, w, h)
		drawCameraTile(canvas, tr, m, full, scene.Cameras[idx])
		if scene.ControlsVisible && tr != nil {
			drawSingleControls(canvas, tr, m, scene.Cameras[idx].Name)
		}
		return
	}

	layout := ComputeGrid(n, w, h, scene.ControlsVisible)
	for i, cam := range scene.Cameras {
		rect := layout.Tiles[i]
		drawCameraTile(canvas, tr, m, rect, cam)
		if scene.ControlsVisible && scene.FocusIndex == i {
			canvas.StrokeRectInside(rect, layout.Gutter, ColorPrimary)
		}
	}
	if scene.ControlsVisible && tr != nil && !layout.Footer.Empty() {
		focusName := ""
		if scene.FocusIndex >= 0 && scene.FocusIndex < n {
			focusName = scene.Cameras[scene.FocusIndex].Name
		}
		drawGridFooter(canvas, tr, m, layout.Footer, focusName)
	}
}

func drawCameraTile(canvas *Canvas, tr *TextRenderer, m Metrics, rect image.Rectangle, cam CameraRender) {
	if rect.Empty() {
		return
	}
	if !cam.Online {
		drawOfflineTile(canvas, tr, m, rect, cam.Name)
		return
	}
	if len(cam.Frame) >= cam.FrameW*cam.FrameH*4 && cam.FrameW > 0 && cam.FrameH > 0 {
		canvas.BlitVideoBGR0(rect, cam.Frame, cam.FrameW, cam.FrameH)
		return
	}
	// Connecting state: pure #161616 surface with no text, icon, or spinner.
	canvas.FillRect(rect, ColorSurface)
}

func drawOfflineTile(canvas *Canvas, tr *TextRenderer, m Metrics, rect image.Rectangle, name string) {
	canvas.FillRect(rect, ColorSurface)
	tileW, tileH := rect.Dx(), rect.Dy()
	dotD := m.DotDiameter

	if tr == nil {
		if dotD <= tileW && dotD <= tileH {
			canvas.DrawCircle(float64(rect.Min.X)+float64(tileW)/2, float64(rect.Min.Y)+float64(tileH)/2, float64(dotD), ColorOrange)
		}
		return
	}

	statusW := tr.Measure(OfflineLabel, false, m.HintFontSize)
	statusGroupW := dotD + m.DotGap + statusW
	statusH := m.HintLineHeight
	maxTextW := tileW - 2*m.TilePadX

	// Small-tile fallback: if even the status line doesn't fit, retain only the orange dot.
	if statusH > tileH || maxTextW <= 0 || statusGroupW > maxTextW {
		if dotD <= tileW && dotD <= tileH {
			canvas.DrawCircle(
				float64(rect.Min.X)+float64(tileW)/2,
				float64(rect.Min.Y)+float64(tileH)/2,
				float64(dotD),
				ColorOrange,
			)
		}
		return
	}

	// Check if the full 2-line group (camera name + vertical gap + dot + "Offline") fits.
	truncName := ""
	if maxTextW > 0 {
		truncName = tr.Truncate(name, true, m.NameFontSize, maxTextW)
	}
	total2H := m.NameLineHeight + m.OfflineVGap + statusH
	showName := truncName != "" && total2H <= tileH

	var statusTop int
	if showName {
		groupTop := rect.Min.Y + (tileH-total2H)/2
		rtName := tr.render(truncName, true, m.NameFontSize, 0)
		nameX := rect.Min.X + (tileW-rtName.width)/2
		canvas.BlitAlphaMask(nameX-rtName.pad, groupTop-rtName.pad, rtName.glyphs, ColorPrimary)
		statusTop = groupTop + m.NameLineHeight + m.OfflineVGap
	} else {
		statusTop = rect.Min.Y + (tileH-statusH)/2
	}

	rtStatus := tr.render(OfflineLabel, false, m.HintFontSize, 0)
	actualStatusW := dotD + m.DotGap + rtStatus.width
	startX := rect.Min.X + (tileW-actualStatusW)/2
	dotCX := float64(startX) + float64(dotD)/2.0
	dotCY := float64(statusTop) + float64(statusH)/2.0
	canvas.DrawCircle(dotCX, dotCY, float64(dotD), ColorOrange)
	canvas.BlitAlphaMask(startX+dotD+m.DotGap-rtStatus.pad, statusTop-rtStatus.pad, rtStatus.glyphs, ColorSecondary)
}

func drawGridFooter(canvas *Canvas, tr *TextRenderer, m Metrics, footer image.Rectangle, focusName string) {
	canvas.FillRect(footer, ColorBlack)
	usableW := footer.Dx() - 2*m.Inset
	if usableW <= 0 {
		return
	}

	hint := tr.Truncate(tr.KeyHint(), false, m.HintFontSize, usableW)
	rtHint := tr.render(hint, false, m.HintFontSize, 0)
	hintX := footer.Max.X - m.Inset - rtHint.width
	hintY := footer.Min.Y + (footer.Dy()-m.HintLineHeight)/2
	canvas.BlitAlphaMask(hintX-rtHint.pad, hintY-rtHint.pad, rtHint.glyphs, ColorSecondary)

	if focusName == "" {
		return
	}
	availNameW := hintX - (footer.Min.X + m.Inset) - m.FooterGap
	if availNameW <= 0 {
		return
	}
	truncName := tr.Truncate(focusName, true, m.NameFontSize, availNameW)
	if truncName == "" {
		return
	}
	rtName := tr.render(truncName, true, m.NameFontSize, 0)
	nameX := footer.Min.X + m.Inset
	nameY := footer.Min.Y + (footer.Dy()-m.NameLineHeight)/2
	canvas.BlitAlphaMask(nameX-rtName.pad, nameY-rtName.pad, rtName.glyphs, ColorPrimary)
}

func drawSingleControls(canvas *Canvas, tr *TextRenderer, m Metrics, name string) {
	maxW := m.Width - 2*m.Inset
	if maxW <= 0 {
		return
	}

	if truncName := tr.Truncate(name, true, m.NameFontSize, maxW); truncName != "" {
		rtName := tr.render(truncName, true, m.NameFontSize, m.OutlinePx)
		x := m.Inset - rtName.pad
		y := m.Inset - rtName.pad
		canvas.BlitAlphaMask(x, y, rtName.outline, ColorBlack)
		canvas.BlitAlphaMask(x, y, rtName.glyphs, ColorPrimary)
	}

	if hint := tr.Truncate(tr.KeyHint(), false, m.HintFontSize, maxW); hint != "" {
		rtHint := tr.render(hint, false, m.HintFontSize, m.OutlinePx)
		x := m.Inset - rtHint.pad
		y := m.Height - m.Inset - m.HintLineHeight - rtHint.pad
		canvas.BlitAlphaMask(x, y, rtHint.outline, ColorBlack)
		canvas.BlitAlphaMask(x, y, rtHint.glyphs, ColorSecondary)
	}
}
