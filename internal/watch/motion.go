package watch

import (
	"math"

	"github.com/Kron00/jiris/internal/model"
)

// cell is the size of the squares that motion compares, in pixels of the small picture. The mean
// of a square hides the noise of a camera at night.
const cell = 4

// motion finds changes against a slow average of the last seconds.
type motion struct {
	columns, rows int
	masked        []bool
	open          int // squares without a mask
	background    []float32
	level         float32 // how much a square has to change
	share         float64 // how many squares have to change
	seen          int
	streak        int
}

func newMotion(width, height int, settings model.MotionSettings) *motion {
	m := &motion{columns: width / cell, rows: height / cell}
	m.masked = make([]bool, m.columns*m.rows)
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

// look compares a picture (RGB, stride in bytes) and says if something moves.
func (m *motion) look(rgb []byte, stride int) bool {
	first := m.background == nil
	if first {
		m.background = make([]float32, m.columns*m.rows)
	}
	now := make([]float32, len(m.background))
	changed := 0
	for i := range now {
		if m.masked[i] {
			continue
		}
		sum, start := 0, i/m.columns*cell*stride+i%m.columns*cell*3
		for y := range cell {
			row := rgb[start+y*stride:]
			for x := range cell {
				sum += 2*int(row[x*3]) + 5*int(row[x*3+1]) + int(row[x*3+2]) // brightness
			}
		}
		now[i] = float32(sum) / (8 * cell * cell)
		if d := now[i] - m.background[i]; d > m.level || d < -m.level {
			changed++
		}
	}
	m.seen++
	// The first pictures, a lamp, a cloud or the switch to infrared change everything at once.
	if first || m.seen < 5 || changed*2 > m.open {
		copy(m.background, now)
		m.streak = 0
		return false
	}
	for i := range now {
		m.background[i] += (now[i] - m.background[i]) * 0.05
	}
	if m.open > 0 && changed > 0 && float64(changed) >= m.share*float64(m.open) {
		m.streak++
	} else {
		m.streak = 0
	}
	return m.streak >= 2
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
