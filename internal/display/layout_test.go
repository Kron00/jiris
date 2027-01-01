package display

import (
	"fmt"
	"math"
	"testing"
)

func TestComputeGridResolutionsAndCounts(t *testing.T) {
	resolutions := []struct {
		name string
		w, h int
		wide bool
	}{
		{"720p", 1280, 720, true},
		{"1080p", 1920, 1080, true},
		{"3x2_2256x1504", 2256, 1504, false},
		{"4K", 3840, 2160, true},
		{"16x10_1920x1200", 1920, 1200, false},
	}

	for _, res := range resolutions {
		t.Run(res.name, func(t *testing.T) {
			for _, footer := range []bool{false, true} {
				for n := 1; n <= 100; n++ {
					g := ComputeGrid(n, res.w, res.h, footer)
					if len(g.Tiles) != n {
						t.Fatalf("n=%d footer=%v: len(Tiles)=%d, want %d", n, footer, len(g.Tiles), n)
					}

					// Verify exact column rules.
					wantCols := int(math.Ceil(math.Sqrt(float64(n))))
					switch {
					case n == 1:
						wantCols = 1
					case n == 2 && !res.wide:
						wantCols = 1
					case n <= 4:
						wantCols = 2
					case n <= 6 && !res.wide:
						wantCols = 2
					}
					wantRows := (n + wantCols - 1) / wantCols
					if g.Cols != wantCols || g.Rows != wantRows {
						t.Fatalf("n=%d footer=%v: grid=%dx%d, want %dx%d", n, footer, g.Cols, g.Rows, wantCols, wantRows)
					}

					// Single camera fills the entire screen directly with zero black bars.
					if n == 1 {
						r := g.Tiles[0]
						if r.Min.X != 0 || r.Min.Y != 0 || r.Max.X != res.w || r.Max.Y != res.h {
							t.Fatalf("n=1 footer=%v: tile=%v, want (0,0)-(%d,%d)", footer, r, res.w, res.h)
						}
						if !g.Footer.Empty() {
							t.Fatalf("n=1 footer=%v: unexpected grid footer %v", footer, g.Footer)
						}
						continue
					}

					m := ComputeMetrics(res.w, res.h)
					wantV := res.h
					if footer {
						wantV = res.h - m.FooterHeight
						if g.Footer.Min.Y != wantV || g.Footer.Max.Y != res.h || g.Footer.Dx() != res.w {
							t.Fatalf("n=%d footer=true: footer=%v, want (0,%d)-(%d,%d)", n, g.Footer, wantV, res.w, res.h)
						}
					} else if !g.Footer.Empty() {
						t.Fatalf("n=%d footer=false: expected empty footer, got %v", n, g.Footer)
					}

					// Zero out-of-bounds pixels, positive sizes, aspect within [1.50, 2.10], and exact gutters.
					for i, r := range g.Tiles {
						if r.Empty() || r.Dx() <= 0 || r.Dy() <= 0 {
							t.Fatalf("n=%d footer=%v tile %d empty: %v", n, footer, i, r)
						}
						if r.Min.X < 0 || r.Min.Y < 0 || r.Max.X > res.w || r.Max.Y > wantV {
							t.Fatalf("n=%d footer=%v tile %d out of bounds: %v not in [0,%d)x[0,%d)", n, footer, i, r, res.w, wantV)
						}
						// Aspect tolerance accounts for integer pixel rounding of cumulative division.
						aspect := float64(r.Dx()) / float64(r.Dy())
						if aspect < 1.44 || aspect > 2.16 {
							t.Fatalf("n=%d footer=%v tile %d (%dx%d) aspect=%.3f outside [1.50,2.10] tolerance", n, footer, i, r.Dx(), r.Dy(), aspect)
						}
						// Check gutter with right neighbor on the same row.
						row, col := i/g.Cols, i%g.Cols
						if col+1 < g.Cols && i+1 < n {
							gap := g.Tiles[i+1].Min.X - r.Max.X
							if gap != g.Gutter {
								t.Fatalf("n=%d footer=%v tile %d->%d horizontal gap=%d, want %d", n, footer, i, i+1, gap, g.Gutter)
							}
						}
						// Check vertical gutter with tile directly below (when next row is complete).
						below := (row+1)*g.Cols + col
						if below < n && (row+1 < g.Rows-1 || n%g.Cols == 0) {
							gap := g.Tiles[below].Min.Y - r.Max.Y
							if gap != g.Gutter {
								t.Fatalf("n=%d footer=%v tile %d->%d vertical gap=%d, want %d", n, footer, i, below, gap, g.Gutter)
							}
						}
					}

					// Non-overlapping tiles.
					for i := range g.Tiles {
						for j := i + 1; j < len(g.Tiles); j++ {
							if !g.Tiles[i].Intersect(g.Tiles[j]).Empty() {
								t.Fatalf("n=%d footer=%v tiles %d (%v) and %d (%v) overlap", n, footer, i, g.Tiles[i], j, g.Tiles[j])
							}
						}
					}

					// 3-camera layout: 2 on top, 1 centered on bottom.
					if n == 3 {
						topLeft, topRight, bottom := g.Tiles[0], g.Tiles[1], g.Tiles[2]
						if topLeft.Min.Y != topRight.Min.Y || bottom.Min.Y <= topLeft.Max.Y {
							t.Fatalf("n=3 footer=%v unexpected 2+1 vertical positions: %v %v %v", footer, topLeft, topRight, bottom)
						}
						leftMargin := bottom.Min.X - topLeft.Min.X
						rightMargin := topRight.Max.X - bottom.Max.X
						if diff := leftMargin - rightMargin; diff < -1 || diff > 1 {
							t.Fatalf("n=3 footer=%v bottom tile not centered: leftMargin=%d rightMargin=%d (tiles=%v)", footer, leftMargin, rightMargin, g.Tiles)
						}
					}
				}
			}
		})
	}
}

func TestComputeMetricsScaling(t *testing.T) {
	cases := []struct {
		h          int
		wantGutter int
		wantFooter int
		wantInset  int
		wantName   int
		wantHint   int
		wantDot    int
	}{
		{720, 2, 37, 19, 18, 14, 5},
		{1080, 2, 56, 28, 24, 18, 8},
		{1504, 3, 78, 39, 33, 25, 11},
		{2160, 4, 112, 56, 48, 36, 16},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("H%d", tc.h), func(t *testing.T) {
			m := ComputeMetrics(tc.h*16/9, tc.h)
			if m.Gutter != tc.wantGutter || m.FooterHeight != tc.wantFooter || m.Inset != tc.wantInset ||
				m.NameFontSize != tc.wantName || m.HintFontSize != tc.wantHint || m.DotDiameter != tc.wantDot {
				t.Fatalf("metrics(H=%d) = %+v, want gutter=%d footer=%d inset=%d name=%d hint=%d dot=%d",
					tc.h, m, tc.wantGutter, tc.wantFooter, tc.wantInset, tc.wantName, tc.wantHint, tc.wantDot)
			}
		})
	}
}
