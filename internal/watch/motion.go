package watch

import (
	"image"
	"math"
	"slices"

	"github.com/Kron00/jiris/internal/model"
)

// motionBlob is one connected region of changed cells in working-frame pixel coordinates.
type motionBlob struct {
	rect  image.Rectangle
	cells int
}

// motionResult describes what moved in one frame.
type motionResult struct {
	moved bool         // sustained motion (streak >= 2): for motion timeline and motion-only events
	wake  bool         // coherent motion on this frame (streak >= 1): wakes burst sampling and detector
	blobs []motionBlob // top connected motion regions in working-frame pixels
}

// motion finds changes against a slow average of the last seconds, without per-frame allocations,
// and groups changed cells into connected motion regions for ROI cropping.
type motion struct {
	width, height int
	cell          int
	columns, rows int
	masked        []bool
	open          int // squares without a mask
	background    []float32
	now           []float32
	active        []uint8
	visited       []uint8
	queue         []int
	blobs         []motionBlob
	level         float32 // how much a square has to change
	share         float64 // how many squares have to change
	seen          int
	streak        int
}

func newMotion(width, height int, settings model.MotionSettings) *motion {
	// Keep the grid near ~80 columns at any working resolution so CPU stays tiny (<100 us)
	// and sensitivity stays consistent between 320p, 640p, 960p and 720p frames.
	cell := max(4, (width+40)/80)
	columns, rows := max(width/cell, 1), max(height/cell, 1)
	n := columns * rows
	m := &motion{
		width:   width,
		height:  height,
		cell:    cell,
		columns: columns,
		rows:    rows,
		masked:  make([]bool, n),
		now:     make([]float32, n),
		active:  make([]uint8, n),
		visited: make([]uint8, n),
		queue:   make([]int, 0, min(n, 512)),
	}
	for i := range m.masked {
		at := model.Point{(float64(i%m.columns) + .5) / float64(m.columns), (float64(i/m.columns) + .5) / float64(m.rows)}
		for _, mask := range settings.Masks {
			m.masked[i] = m.masked[i] || inside(mask, at)
		}
		if !m.masked[i] {
			m.open++
		}
	}
	// 50 is a person far away in the yard: 0.3 % of the picture. 100 is one square.
	m.share = 0.003 * math.Pow(10, float64(50-settings.Sensitivity)/50)
	m.level = 10 + float32(100-settings.Sensitivity)*0.16
	return m
}

// look compares an RGB24 picture (stride in bytes) and says if sustained motion occurred.
func (m *motion) look(rgb []byte, stride int) bool {
	return m.lookRGB(rgb, stride).moved
}

// lookRGB compares an RGB24 picture and returns full motion + ROI cluster info.
func (m *motion) lookRGB(rgb []byte, stride int) motionResult {
	first := m.background == nil
	if first {
		m.background = make([]float32, len(m.now))
	}
	step := max(m.cell/4, 1)
	samples := (m.cell + step - 1) / step
	scale := float32(1) / float32(8*samples*samples)
	changed := 0
	for r := range m.rows {
		rowBase := r * m.cell * stride
		idxBase := r * m.columns
		for c := range m.columns {
			i := idxBase + c
			if m.masked[i] {
				m.active[i] = 0
				continue
			}
			sum, colOff := 0, c*m.cell*3
			for dy := 0; dy < m.cell; dy += step {
				row := rgb[rowBase+dy*stride+colOff:]
				for dx := 0; dx < m.cell; dx += step {
					o := dx * 3
					sum += 2*int(row[o]) + 5*int(row[o+1]) + int(row[o+2])
				}
			}
			v := float32(sum) * scale
			m.now[i] = v
			if d := v - m.background[i]; d > m.level || d < -m.level {
				m.active[i] = 1
				changed++
			} else {
				m.active[i] = 0
			}
		}
	}
	return m.finish(first, changed)
}

// lookY compares the Y (luma) plane of a YUV420p picture directly: 3x less memory bandwidth
// than RGB, zero color conversion, and zero heap allocations.
func (m *motion) lookY(y []byte, stride int) motionResult {
	first := m.background == nil
	if first {
		m.background = make([]float32, len(m.now))
	}
	step := max(m.cell/4, 1)
	samples := (m.cell + step - 1) / step
	scale := float32(1) / float32(samples*samples)
	changed := 0
	for r := range m.rows {
		rowBase := r * m.cell * stride
		idxBase := r * m.columns
		for c := range m.columns {
			i := idxBase + c
			if m.masked[i] {
				m.active[i] = 0
				continue
			}
			sum, colOff := 0, c*m.cell
			for dy := 0; dy < m.cell; dy += step {
				row := y[rowBase+dy*stride+colOff:]
				for dx := 0; dx < m.cell; dx += step {
					sum += int(row[dx])
				}
			}
			v := float32(sum) * scale
			m.now[i] = v
			if d := v - m.background[i]; d > m.level || d < -m.level {
				m.active[i] = 1
				changed++
			} else {
				m.active[i] = 0
			}
		}
	}
	return m.finish(first, changed)
}

func (m *motion) finish(first bool, changed int) motionResult {
	m.seen++
	// The first pictures, a lamp, a cloud or the switch to infrared change everything at once.
	if first || m.seen < 5 || changed*2 > m.open {
		copy(m.background, m.now)
		m.streak = 0
		return motionResult{}
	}
	for i, v := range m.now {
		m.background[i] += (v - m.background[i]) * 0.05
	}
	if m.open == 0 || changed == 0 {
		m.streak = 0
		return motionResult{}
	}
	need := m.share * float64(m.open)
	// A distant person on a 4K/720p view may cover only 0.12-0.25% of the frame, forming a
	// compact contiguous blob (4+ adjacent cells) while staying below the scattered-pixel share.
	// Use connected-component coherence to wake the AI detector without letting isolated speckles through.
	coherentNeed := max(4, int(need*0.45))
	aboveShare := float64(changed) >= need
	if !aboveShare && changed < coherentNeed {
		m.streak = 0
		return motionResult{}
	}
	blobs := m.extractBlobs()
	maxBlob := 0
	if len(blobs) > 0 {
		maxBlob = blobs[0].cells
	}
	if aboveShare {
		m.streak++
		coherent := m.streak >= 2 || maxBlob >= 2 || need <= 1.5
		return motionResult{
			moved: m.streak >= 2,
			wake:  coherent,
			blobs: blobs,
		}
	}
	m.streak = 0
	if maxBlob >= coherentNeed {
		return motionResult{
			moved: false,
			wake:  true,
			blobs: blobs,
		}
	}
	return motionResult{}
}

// extractBlobs groups active cells via 8-connected BFS and merges nearby clusters so that
// a walking person's head and legs stay in one ROI while a distant swaying tree stays separate.
func (m *motion) extractBlobs() []motionBlob {
	clear(m.visited)
	m.blobs = m.blobs[:0]
	cols, rows := m.columns, m.rows
	for start := range len(m.active) {
		if m.active[start] == 0 || m.visited[start] != 0 {
			continue
		}
		m.visited[start] = 1
		m.queue = append(m.queue[:0], start)
		minC, maxC := start%cols, start%cols
		minR, maxR := start/cols, start/cols
		count := 0
		for head := 0; head < len(m.queue); head++ {
			cur := m.queue[head]
			count++
			c, r := cur%cols, cur/cols
			if c < minC {
				minC = c
			}
			if c > maxC {
				maxC = c
			}
			if r < minR {
				minR = r
			}
			if r > maxR {
				maxR = r
			}
			r0, r1 := max(r-1, 0), min(r+1, rows-1)
			c0, c1 := max(c-1, 0), min(c+1, cols-1)
			for nr := r0; nr <= r1; nr++ {
				base := nr * cols
				for nc := c0; nc <= c1; nc++ {
					ni := base + nc
					if m.active[ni] != 0 && m.visited[ni] == 0 {
						m.visited[ni] = 1
						m.queue = append(m.queue, ni)
					}
				}
			}
		}
		m.blobs = append(m.blobs, motionBlob{
			rect:  image.Rect(minC*m.cell, minR*m.cell, min((maxC+1)*m.cell, m.width), min((maxR+1)*m.cell, m.height)),
			cells: count,
		})
	}
	if len(m.blobs) == 0 {
		return nil
	}
	// Drop single-cell speckles when larger coherent blobs exist.
	hasMulti := false
	for _, b := range m.blobs {
		if b.cells >= 2 {
			hasMulti = true
			break
		}
	}
	if hasMulti {
		kept := m.blobs[:0]
		for _, b := range m.blobs {
			if b.cells >= 2 {
				kept = append(kept, b)
			}
		}
		m.blobs = kept
	}
	// Merge nearby blobs (within 8% of frame) so separate parts of one walking subject unify.
	gapX, gapY := max(m.width/12, m.cell*3), max(m.height/10, m.cell*3)
	for merged := true; merged; {
		merged = false
		for i := 0; i < len(m.blobs); i++ {
			for j := i + 1; j < len(m.blobs); j++ {
				a, b := m.blobs[i].rect, m.blobs[j].rect
				if a.Min.X-gapX <= b.Max.X && b.Min.X-gapX <= a.Max.X &&
					a.Min.Y-gapY <= b.Max.Y && b.Min.Y-gapY <= a.Max.Y {
					m.blobs[i].rect = a.Union(b)
					m.blobs[i].cells += m.blobs[j].cells
					m.blobs[j] = m.blobs[len(m.blobs)-1]
					m.blobs = m.blobs[:len(m.blobs)-1]
					merged = true
					break
				}
			}
			if merged {
				break
			}
		}
	}
	slices.SortFunc(m.blobs, func(a, b motionBlob) int {
		if a.cells != b.cells {
			if a.cells > b.cells {
				return -1
			}
			return 1
		}
		return 0
	})
	if len(m.blobs) > 2 {
		m.blobs = m.blobs[:2]
	}
	return m.blobs
}

// inside says if a point is in an area.
func inside(area []model.Point, p model.Point) bool {
	in := false
	for i, j := 0, len(area)-1; i < len(area); j, i = i, i+1 {
		a, b := area[i], area[j]
		if (a[1] > p[1]) != (b[1] > p[1]) && p[0] < (b[0]-a[0])*(p[1]-a[1])/(b[1]-a[1])+a[0] {
			in = !in
		}
	}
	return in
}
