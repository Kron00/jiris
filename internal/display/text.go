package display

import (
	"image"
	"image/draw"
	"math"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gomedium"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// Exact user-facing copy for the local camera wall.
const (
	KeyHintUnicode = "1–9 or arrows: switch camera · 0: all cameras · Esc: login prompt"
	KeyHintASCII   = "1-9 or arrows: switch camera | 0: all cameras | Esc: login prompt"
	OfflineLabel   = "Offline"
)

var (
	parsedFontsOnce sync.Once
	parsedRegular   *opentype.Font
	parsedSemibold  *opentype.Font
	parsedFontsErr  error
)

func loadEmbeddedFonts() (*opentype.Font, *opentype.Font, error) {
	parsedFontsOnce.Do(func() {
		parsedRegular, parsedFontsErr = opentype.Parse(goregular.TTF)
		if parsedFontsErr != nil {
			return
		}
		parsedSemibold, parsedFontsErr = opentype.Parse(gomedium.TTF)
	})
	return parsedRegular, parsedSemibold, parsedFontsErr
}

type faceKey struct {
	semibold bool
	sizePx   int
}

type maskCacheKey struct {
	text      string
	semibold  bool
	sizePx    int
	outlinePx int
}

type renderedText struct {
	glyphs  *image.Alpha
	outline *image.Alpha // nil when outlinePx == 0
	pad     int          // outline padding around the logical origin
	width   int          // logical advance width in pixels
	lineH   int          // logical line box height
}

// TextRenderer measures, truncates, and rasterizes antialiased TrueType text.
// It is intended to be used from the compositor goroutine (or guarded by its mutex).
type TextRenderer struct {
	mu       sync.Mutex
	regular  *opentype.Font
	semibold *opentype.Font
	faces    map[faceKey]font.Face
	cache    map[maskCacheKey]*renderedText
}

// NewTextRenderer creates a TextRenderer using the embedded Go Font (Regular + Medium).
func NewTextRenderer() (*TextRenderer, error) {
	reg, semi, err := loadEmbeddedFonts()
	if err != nil {
		return nil, err
	}
	return NewTextRendererFromFonts(reg, semi), nil
}

// NewTextRendererFromFonts creates a TextRenderer from caller-supplied OpenType fonts.
func NewTextRendererFromFonts(regular, semibold *opentype.Font) *TextRenderer {
	if semibold == nil {
		semibold = regular
	}
	return &TextRenderer{
		regular:  regular,
		semibold: semibold,
		faces:    make(map[faceKey]font.Face),
		cache:    make(map[maskCacheKey]*renderedText),
	}
}

func (tr *TextRenderer) faceLocked(semibold bool, sizePx int) font.Face {
	if sizePx < 1 {
		sizePx = 1
	}
	key := faceKey{semibold: semibold, sizePx: sizePx}
	if f, ok := tr.faces[key]; ok {
		return f
	}
	src := tr.regular
	if semibold {
		src = tr.semibold
	}
	f, err := opentype.NewFace(src, &opentype.FaceOptions{
		Size:    float64(sizePx),
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		panic(err)
	}
	tr.faces[key] = f
	return f
}

// HasGlyph reports whether the regular font contains a glyph for r.
func (tr *TextRenderer) HasGlyph(r rune) bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	_, ok := tr.faceLocked(false, 18).GlyphAdvance(r)
	return ok
}

// KeyHint returns the primary Unicode key hint when the font supports en dash
// and middle dot, otherwise the ASCII fallback.
func (tr *TextRenderer) KeyHint() string {
	if tr.HasGlyph('–') && tr.HasGlyph('·') {
		return KeyHintUnicode
	}
	return KeyHintASCII
}

// Measure returns the pixel advance width of single-line text.
func (tr *TextRenderer) Measure(text string, semibold bool, sizePx int) int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return measureFace(tr.faceLocked(semibold, sizePx), text).Ceil()
}

func measureFace(f font.Face, text string) fixed.Int26_6 {
	var total fixed.Int26_6
	prev := rune(-1)
	for _, r := range text {
		if prev >= 0 {
			total += f.Kern(prev, r)
		}
		adv, ok := f.GlyphAdvance(r)
		if !ok {
			adv, _ = f.GlyphAdvance('?')
		}
		total += adv
		prev = r
	}
	return total
}

// splitGraphemes splits text into simple grapheme clusters so truncation does not
// break combining marks, variation selectors, or ZWJ sequences.
func splitGraphemes(text string) []string {
	runes := []rune(text)
	if len(runes) == 0 {
		return nil
	}
	clusters := make([]string, 0, len(runes))
	start := 0
	for i := 1; i < len(runes); i++ {
		r := runes[i]
		prev := runes[i-1]
		join := prev == '\u200d' || r == '\u200d' ||
			unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) || unicode.Is(unicode.Me, r) ||
			(r >= 0xFE00 && r <= 0xFE0F)
		if !join {
			clusters = append(clusters, string(runes[start:i]))
			start = i
		}
	}
	clusters = append(clusters, string(runes[start:]))
	return clusters
}

// Truncate fits single-line text within maxWidth pixels, appending "…" at a
// grapheme/rune boundary when truncation is needed.
func (tr *TextRenderer) Truncate(text string, semibold bool, sizePx, maxWidth int) string {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" || maxWidth <= 0 {
		return ""
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	f := tr.faceLocked(semibold, sizePx)
	limit := fixed.I(maxWidth)
	if measureFace(f, text) <= limit {
		return text
	}
	ellipsis := "…"
	if _, ok := f.GlyphAdvance('…'); !ok {
		ellipsis = "..."
	}
	if measureFace(f, ellipsis) > limit {
		return ""
	}
	clusters := splitGraphemes(text)
	// Binary search the longest grapheme prefix that fits with the ellipsis.
	lo, hi := 0, len(clusters)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		candidate := strings.TrimRightFunc(strings.Join(clusters[:mid], ""), unicode.IsSpace) + ellipsis
		if measureFace(f, candidate) <= limit {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 {
		return ellipsis
	}
	return strings.TrimRightFunc(strings.Join(clusters[:lo], ""), unicode.IsSpace) + ellipsis
}

// render returns cached glyph (and optional outline) alpha masks for single-line text.
func (tr *TextRenderer) render(text string, semibold bool, sizePx, outlinePx int) *renderedText {
	if outlinePx < 0 {
		outlinePx = 0
	}
	key := maskCacheKey{text: text, semibold: semibold, sizePx: sizePx, outlinePx: outlinePx}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if cached, ok := tr.cache[key]; ok {
		return cached
	}
	if len(tr.cache) >= 256 {
		clear(tr.cache)
	}

	f := tr.faceLocked(semibold, sizePx)
	lineH := int(math.Ceil(float64(sizePx) * 1.25))
	fm := f.Metrics()
	ascent := fm.Ascent.Ceil()
	descent := fm.Descent.Ceil()
	baselineY := (lineH + ascent - descent) / 2
	if baselineY < ascent {
		baselineY = ascent
	}

	advW := measureFace(f, text).Ceil()
	pad := outlinePx + 2 // extra margin for antialiased side-bearings
	imgW := max(1, advW+2*pad)
	imgH := max(lineH, baselineY+descent) + 2*pad

	glyphs := image.NewAlpha(image.Rect(0, 0, imgW, imgH))
	dot := fixed.Point26_6{X: fixed.I(pad), Y: fixed.I(pad + baselineY)}
	prev := rune(-1)
	for _, r := range text {
		if prev >= 0 {
			dot.X += f.Kern(prev, r)
		}
		dr, mask, maskp, adv, ok := f.Glyph(dot, r)
		if !ok {
			dr, mask, maskp, adv, ok = f.Glyph(dot, '?')
		}
		if ok && mask != nil {
			draw.DrawMask(glyphs, dr, image.Opaque, image.Point{}, mask, maskp, draw.Over)
		}
		dot.X += adv
		prev = r
	}

	var outline *image.Alpha
	if outlinePx > 0 {
		outline = dilateAlpha(glyphs, outlinePx)
	}
	res := &renderedText{
		glyphs:  glyphs,
		outline: outline,
		pad:     pad,
		width:   advW,
		lineH:   lineH,
	}
	tr.cache[key] = res
	return res
}

// dilateAlpha computes a circular disk morphological dilation of radius r pixels.
func dilateAlpha(src *image.Alpha, r int) *image.Alpha {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewAlpha(image.Rect(0, 0, w, h))
	if r <= 0 {
		copy(dst.Pix, src.Pix)
		return dst
	}
	type offset struct{ dx, dy int }
	var kernel []offset
	r2 := r * r
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			if dx*dx+dy*dy <= r2 {
				kernel = append(kernel, offset{dx, dy})
			}
		}
	}
	for y := range h {
		rowOff := y * src.Stride
		for x := range w {
			a := src.Pix[rowOff+x]
			if a == 0 {
				continue
			}
			for _, k := range kernel {
				nx, ny := x+k.dx, y+k.dy
				if nx >= 0 && nx < w && ny >= 0 && ny < h {
					idx := ny*dst.Stride + nx
					if a > dst.Pix[idx] {
						dst.Pix[idx] = a
					}
				}
			}
		}
	}
	return dst
}
