package display

import (
	"encoding/binary"
	"image"
	"strings"
	"testing"
)

func TestTextRendererCopyAndTruncation(t *testing.T) {
	tr, err := NewTextRenderer()
	if err != nil {
		t.Fatalf("NewTextRenderer: %v", err)
	}
	if got := tr.KeyHint(); got != KeyHintUnicode {
		t.Fatalf("KeyHint() = %q, want verbatim Unicode %q", got, KeyHintUnicode)
	}
	if !tr.HasGlyph('–') || !tr.HasGlyph('·') || !tr.HasGlyph('…') {
		t.Fatal("embedded font missing required Unicode punctuation glyphs")
	}

	full := "Front Driveway North Entrance Camera"
	fullW := tr.Measure(full, true, 24)
	if got := tr.Truncate(full, true, 24, fullW); got != full {
		t.Fatalf("Truncate at full width = %q, want %q", got, full)
	}
	narrow := fullW / 2
	trunc := tr.Truncate(full, true, 24, narrow)
	if !strings.HasSuffix(trunc, "…") {
		t.Fatalf("Truncate(%d) = %q, expected ellipsis suffix", narrow, trunc)
	}
	if w := tr.Measure(trunc, true, 24); w > narrow {
		t.Fatalf("truncated string width %d exceeds limit %d (%q)", w, narrow, trunc)
	}

	// Grapheme safety: combining acute accent must stay attached to its base rune.
	combined := "Cafe\u0301 Camera Extra Long Name"
	for maxW := 20; maxW <= 200; maxW += 7 {
		out := tr.Truncate(combined, true, 24, maxW)
		if strings.HasPrefix(out, "\u0301") || out == "Cafe…" {
			// "Cafe…" would mean the combining accent U+0301 was stripped from "e\u0301".
			t.Fatalf("combining mark split at maxW=%d: %q", maxW, out)
		}
	}
}

func TestFramebufferEncodingAndOffsets(t *testing.T) {
	c := NewCanvas(4, 2)
	c.FillRect(image.Rect(0, 0, 1, 1), ColorBlack)
	c.FillRect(image.Rect(1, 0, 2, 1), ColorSurface)
	c.FillRect(image.Rect(2, 0, 3, 1), ColorPrimary)
	c.FillRect(image.Rect(3, 0, 4, 1), ColorOrange) // #F45119 -> BGR0: 19 51 F4 00
	c.FillRect(image.Rect(0, 1, 4, 2), ColorSecondary)

	// Verify BGR0 raw memory layout directly.
	orangeOff := 3 * 4
	if got := c.Pix[orangeOff : orangeOff+4]; got[0] != 0x19 || got[1] != 0x51 || got[2] != 0xF4 || got[3] != 0x00 {
		t.Fatalf("orange BGR0 bytes = %x, want 1951f400", got)
	}

	// Standard BGR0 with padded line_length (32 bytes > 16 bytes) and xoffset=1, yoffset=1.
	info := FBInfo{
		Width:      4,
		Height:     2,
		XOffset:    1,
		YOffset:    1,
		LineLength: 32,
		Format:     StandardBGR0,
	}
	fb := make([]byte, 32*4)
	for i := range fb {
		fb[i] = 0xAA // sentinel in unused/padding regions
	}
	if err := c.WriteToFramebuffer(fb, info); err != nil {
		t.Fatalf("WriteToFramebuffer BGR0: %v", err)
	}
	// Row 0 of fb must remain untouched because YOffset=1.
	for i := range 32 {
		if fb[i] != 0xAA {
			t.Fatalf("row 0 modified at byte %d: got %x", i, fb[i])
		}
	}
	// Pixel (3, 0) in canvas lands at row 1, col 4 (XOffset=1 + 3).
	off := 1*32 + 4*4
	if got := fb[off : off+4]; got[0] != 0x19 || got[1] != 0x51 || got[2] != 0xF4 || got[3] != 0x00 {
		t.Fatalf("BGR0 offset pixel = %x, want 1951f400", got)
	}
	// Padding tail past col 5 must remain untouched.
	if fb[1*32+5*4] != 0xAA {
		t.Fatalf("line_length padding overwritten: %x", fb[1*32+5*4])
	}

	// Non-standard RGB0 (R@0, G@8, B@16).
	rgb0 := info
	rgb0.XOffset, rgb0.YOffset = 0, 0
	rgb0.Format = PixelFormat{BitsPerPixel: 32, RedOffset: 0, RedLength: 8, GreenOffset: 8, GreenLength: 8, BlueOffset: 16, BlueLength: 8}
	fbRGB := make([]byte, 32*2)
	if err := c.WriteToFramebuffer(fbRGB, rgb0); err != nil {
		t.Fatalf("WriteToFramebuffer RGB0: %v", err)
	}
	gotWord := binary.LittleEndian.Uint32(fbRGB[3*4 : 4*4])
	wantWord := uint32(0xF4) | (uint32(0x51) << 8) | (uint32(0x19) << 16)
	if gotWord != wantWord {
		t.Fatalf("RGB0 orange word = %08x, want %08x", gotWord, wantWord)
	}

	// 16bpp RGB565.
	rgb565 := FBInfo{
		Width:      4,
		Height:     2,
		LineLength: 16,
		Format:     PixelFormat{BitsPerPixel: 16, RedOffset: 11, RedLength: 5, GreenOffset: 5, GreenLength: 6, BlueOffset: 0, BlueLength: 5},
	}
	fb16 := make([]byte, 16*2)
	if err := c.WriteToFramebuffer(fb16, rgb565); err != nil {
		t.Fatalf("WriteToFramebuffer RGB565: %v", err)
	}
	if w := binary.LittleEndian.Uint16(fb16[4:6]); w != 0xFFFF {
		t.Fatalf("RGB565 white = %04x, want ffff", w)
	}
}

func solidFrame(w, h int, col Color) []byte {
	pix := make([]byte, w*h*4)
	for i := 0; i < len(pix); i += 4 {
		pix[i+0] = col.B
		pix[i+1] = col.G
		pix[i+2] = col.R
	}
	return pix
}

func TestComposeStatesGridAndSingle(t *testing.T) {
	tr, err := NewTextRenderer()
	if err != nil {
		t.Fatal(err)
	}
	const W, H = 1280, 720
	canvas := NewCanvas(W, H)

	// 1. Grid with 3 cameras: Live, Connecting (#161616), Offline (#161616 + name + orange dot + Offline).
	// Launch controls visible with FocusIndex = -1 (hint alone in footer, no focus stroke).
	rest := ComputeGrid(3, W, H, false)
	liveFrame := solidFrame(rest.Tiles[0].Dx(), rest.Tiles[0].Dy(), Color{0x20, 0x80, 0x40})

	scene := Scene{
		Cameras: []CameraRender{
			{ID: "c1", Name: "Driveway", Online: true, Frame: liveFrame, FrameW: rest.Tiles[0].Dx(), FrameH: rest.Tiles[0].Dy()},
			{ID: "c2", Name: "Porch", Online: true, Frame: nil}, // connecting
			{ID: "c3", Name: "Backyard", Online: false},         // offline
		},
		SingleIndex:     -1,
		ControlsVisible: true,
		FocusIndex:      -1,
	}
	Compose(canvas, tr, scene)

	withFooter := ComputeGrid(3, W, H, true)
	// Tile 0 (Live): aspect-fill video with no focus stroke.
	if got := canvas.Pixel(withFooter.Tiles[0].Min.X, withFooter.Tiles[0].Min.Y); got != (Color{0x20, 0x80, 0x40}) {
		t.Fatalf("live tile corner at launch = %+v, want video color (no focus stroke)", got)
	}
	// Tile 1 (Connecting): every single pixel must be pure #161616 (no text, icon, or spinner).
	t1 := withFooter.Tiles[1]
	for y := t1.Min.Y; y < t1.Max.Y; y++ {
		for x := t1.Min.X; x < t1.Max.X; x++ {
			if got := canvas.Pixel(x, y); got != ColorSurface {
				t.Fatalf("connecting tile pixel (%d,%d) = %+v, want pure #161616", x, y, got)
			}
		}
	}
	// Tile 2 (Offline): #161616 corner + orange #F45119 dot + white name + #A3A3A3 Offline text.
	t2 := withFooter.Tiles[2]
	if got := canvas.Pixel(t2.Min.X+2, t2.Min.Y+2); got != ColorSurface {
		t.Fatalf("offline tile background = %+v, want #161616", got)
	}
	var sawOrange, sawWhite, sawSecondary bool
	for y := t2.Min.Y; y < t2.Max.Y; y++ {
		for x := t2.Min.X; x < t2.Max.X; x++ {
			p := canvas.Pixel(x, y)
			if p == ColorOrange {
				sawOrange = true
			}
			if p.R > 220 && p.G > 220 && p.B > 220 {
				sawWhite = true
			}
			if p.R > 120 && p.R < 180 && p.R == p.G && p.G == p.B {
				sawSecondary = true
			}
		}
	}
	if !sawOrange || !sawWhite || !sawSecondary {
		t.Fatalf("offline tile missing elements: orange=%v white=%v secondary=%v", sawOrange, sawWhite, sawSecondary)
	}

	// Footer (launch): hint right-aligned (#A3A3A3) with no white name on the left.
	footer := withFooter.Footer
	var footerLeftWhite, footerRightHint bool
	for y := footer.Min.Y; y < footer.Max.Y; y++ {
		for x := 0; x < W/3; x++ {
			p := canvas.Pixel(x, y)
			if p.R > 200 && p.G > 200 && p.B > 200 {
				footerLeftWhite = true
			}
		}
		for x := W / 2; x < W; x++ {
			p := canvas.Pixel(x, y)
			if p.R > 80 && p.R == p.G && p.G == p.B {
				footerRightHint = true
			}
		}
	}
	if footerLeftWhite {
		t.Fatal("launch grid footer unexpectedly drew white name on left when FocusIndex=-1")
	}
	if !footerRightHint {
		t.Fatal("launch grid footer missing key hint on right")
	}

	// 2. Arrow navigation (FocusIndex = 0): white focus stroke inside tile 0 + white name left in footer.
	scene.FocusIndex = 0
	Compose(canvas, tr, scene)
	t0 := withFooter.Tiles[0]
	if got := canvas.Pixel(t0.Min.X, t0.Min.Y); got != ColorPrimary {
		t.Fatalf("focused tile top-left = %+v, want #FFFFFF stroke", got)
	}
	if got := canvas.Pixel(t0.Max.X-1, t0.Max.Y-1); got != ColorPrimary {
		t.Fatalf("focused tile bottom-right = %+v, want #FFFFFF stroke", got)
	}
	// Gutter immediately outside tile 0 must stay pure black #000000.
	if got := canvas.Pixel(t0.Max.X, t0.Min.Y+5); got != ColorBlack {
		t.Fatalf("gutter outside focused tile = %+v, want #000000", got)
	}
	// Interior of tile 0 inside the focus stroke still shows live video.
	if got := canvas.Pixel(t0.Min.X+withFooter.Gutter+2, t0.Min.Y+withFooter.Gutter+2); got != (Color{0x20, 0x80, 0x40}) {
		t.Fatalf("focused tile interior = %+v, want video color", got)
	}
	footerLeftWhite = false
	for y := footer.Min.Y; y < footer.Max.Y; y++ {
		for x := 0; x < W/3; x++ {
			p := canvas.Pixel(x, y)
			if p.R > 200 && p.G > 200 && p.B > 200 {
				footerLeftWhite = true
			}
		}
	}
	if !footerLeftWhite {
		t.Fatal("arrow-navigated grid footer missing white camera name on left")
	}

	// 3. Controls hidden (3 s expiry): footer disappears cleanly, full height restored.
	scene.ControlsVisible = false
	Compose(canvas, tr, scene)
	// Bottom edge of tile 2 now extends past the old footer start.
	if rest.Tiles[2].Max.Y <= footer.Min.Y {
		t.Fatalf("expected rest tile 2 bottom (%d) to extend into old footer (%d)", rest.Tiles[2].Max.Y, footer.Min.Y)
	}
	if got := canvas.Pixel(rest.Tiles[0].Min.X, rest.Tiles[0].Min.Y); got != (Color{0x20, 0x80, 0x40}) {
		t.Fatalf("focus stroke did not clear when controls hidden: got %+v", got)
	}

	// 4. Single-camera full screen with controls: zero black bars + outlined text with NO backing rect.
	brightFrame := solidFrame(W, H, Color{0xCC, 0xCC, 0xCC})
	singleScene := Scene{
		Cameras: []CameraRender{
			{ID: "c1", Name: "Driveway", Online: true, Frame: brightFrame, FrameW: W, FrameH: H},
		},
		SingleIndex:     0,
		ControlsVisible: true,
	}
	Compose(canvas, tr, singleScene)
	// Corners have video pixels (zero black bars, zero translucent bar/pill).
	for _, pt := range []image.Point{{0, 0}, {W - 1, 0}, {0, H - 1}, {W - 1, H - 1}} {
		if got := canvas.Pixel(pt.X, pt.Y); got != (Color{0xCC, 0xCC, 0xCC}) {
			t.Fatalf("single-camera corner %v = %+v, want bright video (no bars or panels)", pt, got)
		}
	}
	// Top-left name region has black outline pixels, white glyph pixels, AND untouched video pixels.
	m := ComputeMetrics(W, H)
	var sawOutlineBlack, sawGlyphWhite, sawVideoThrough bool
	for y := m.Inset; y < m.Inset+m.NameLineHeight; y++ {
		for x := m.Inset; x < m.Inset+180; x++ {
			p := canvas.Pixel(x, y)
			switch {
			case p == ColorBlack:
				sawOutlineBlack = true
			case p == ColorPrimary:
				sawGlyphWhite = true
			case p == (Color{0xCC, 0xCC, 0xCC}):
				sawVideoThrough = true
			}
		}
	}
	if !sawOutlineBlack || !sawGlyphWhite || !sawVideoThrough {
		t.Fatalf("single-camera outlined text check failed: blackOutline=%v whiteGlyph=%v videoThrough=%v",
			sawOutlineBlack, sawGlyphWhite, sawVideoThrough)
	}
}

func TestOfflineSmallTileFallbacks(t *testing.T) {
	tr, err := NewTextRenderer()
	if err != nil {
		t.Fatal(err)
	}
	m := ComputeMetrics(1280, 720)

	// Case A: Short tile where 2-line group exceeds height, but status fits -> omit name, keep dot + Offline.
	cShort := NewCanvas(240, 32)
	drawOfflineTile(cShort, tr, m, image.Rect(0, 0, 240, 32), "Very Long Camera Name")
	var sawOrange, sawWhite, sawSecondary bool
	for y := range 32 {
		for x := range 240 {
			p := cShort.Pixel(x, y)
			if p == ColorOrange {
				sawOrange = true
			}
			if p.R > 200 && p.G > 200 && p.B > 200 {
				sawWhite = true
			}
			if p.R > 100 && p.R < 180 && p.R == p.G && p.G == p.B {
				sawSecondary = true
			}
		}
	}
	if !sawOrange || !sawSecondary || sawWhite {
		t.Fatalf("short offline tile fallback wrong: orange=%v secondary=%v white(should be false)=%v", sawOrange, sawSecondary, sawWhite)
	}

	// Case B: Very narrow tile where status doesn't fit -> retain ONLY orange dot.
	cTiny := NewCanvas(40, 32)
	drawOfflineTile(cTiny, tr, m, image.Rect(0, 0, 40, 32), "Cam")
	sawOrange, sawWhite, sawSecondary = false, false, false
	for y := range 32 {
		for x := range 40 {
			p := cTiny.Pixel(x, y)
			if p == ColorOrange {
				sawOrange = true
			}
			if p.R > 200 && p.G > 200 && p.B > 200 {
				sawWhite = true
			}
			if p.R > 100 && p.R < 180 && p.R == p.G && p.G == p.B {
				sawSecondary = true
			}
		}
	}
	if !sawOrange || sawWhite || sawSecondary {
		t.Fatalf("tiny offline tile fallback wrong: orange=%v white=%v secondary=%v", sawOrange, sawWhite, sawSecondary)
	}
}
