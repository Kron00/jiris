package watch

import (
	"math"
	"slices"
	"time"

	"github.com/Kron00/jiris/internal/detect"
	"github.com/Kron00/jiris/internal/model"
)

const (
	lost          = 4 * time.Second // without a detection for this long, an object is gone
	remembered    = 24 * time.Hour
	fastConfirmAt = 0.72 // confident person/animal score that confirms in 2 frames instead of 3
)

// Things that a detector mixes up from picture to picture are one group.
var groups = map[string]string{"car": "vehicle", "truck": "vehicle", "bus": "vehicle"}

func group(label string) string {
	if g := groups[label]; g != "" {
		return g
	}
	return label
}

// needsMove: these stand around all day. They are an event only when they move.
func needsMove(label string) bool {
	switch label {
	case "car", "truck", "bus", "bicycle", "motorcycle", "boat":
		return true
	}
	return false
}

type track struct {
	group       string
	votes       map[string]float64 // label to the sum of its scores
	box, start  [4]float64
	vx, vy      float64 // smoothed center velocity (normalized units / second)
	hits        int
	first, last time.Time
	still       time.Time // since when it has not moved
	stillBox    [4]float64
	known       bool // it stood here before
	moved       bool
	best        detect.Box
	bestAt      time.Time
	entered     map[string]time.Time // zone ID to when
	zones       []string
	event       *model.Event
}

func (t *track) label() string {
	best := ""
	for label, score := range t.votes {
		if best == "" || score > t.votes[best] || score == t.votes[best] && label < best {
			best = label
		}
	}
	return best
}

// predicted estimates where this track is at now using damped constant velocity, keeping
// fast-moving people and cars attached to one track across short occlusions.
func (t *track) predicted(now time.Time) [4]float64 {
	if t.hits < 2 {
		return t.box
	}
	dt := min(max(now.Sub(t.last).Seconds(), 0), 0.5)
	if dt == 0 {
		return t.box
	}
	dx := max(-0.2, min(0.2, t.vx*dt))
	dy := max(-0.2, min(0.2, t.vy*dt))
	return [4]float64{
		max(0, min(1-t.box[2], t.box[0]+dx)),
		max(0, min(1-t.box[3], t.box[1]+dy)),
		t.box[2],
		t.box[3],
	}
}

type parked struct {
	group string
	box   [4]float64
	seen  time.Time
}

// tracker follows the objects of one camera from picture to picture.
type tracker struct {
	zones  []model.Zone
	tracks []*track
	parked []parked
}

func overlap(a, b [4]float64) float64 {
	w := min(a[0]+a[2], b[0]+b[2]) - max(a[0], b[0])
	h := min(a[1]+a[3], b[1]+b[3]) - max(a[1], b[1])
	if w <= 0 || h <= 0 {
		return 0
	}
	return w * h / (a[2]*a[3] + b[2]*b[3] - w*h)
}

// distance between the centers, compared with the size of a.
func distance(a, b [4]float64) float64 {
	return math.Hypot(a[0]+a[2]/2-b[0]-b[2]/2, a[1]+a[3]/2-b[1]-b[3]/2) / max(a[2], a[3], 0.01)
}

func movedFrom(a, b [4]float64) bool { return distance(a, b) > 0.35 && overlap(a, b) < 0.6 }

// add takes the objects of one picture. It returns the tracks that are an event now, and those that ended.
func (k *tracker) add(boxes []detect.Box, now time.Time) (live, ended []*track) {
	type pair struct {
		t     *track
		i     int
		value float64
	}
	var pairs []pair
	for _, t := range k.tracks {
		pred := t.predicted(now)
		for i, b := range boxes {
			if group(b.Label) != t.group {
				continue
			}
			// Match against both last position and velocity-predicted position so sudden stops
			// and fast sprints both stay linked.
			o := max(overlap(t.box, b.Box), overlap(pred, b.Box))
			d := min(distance(t.box, b.Box), distance(pred, b.Box))
			if o > 0.15 || d < 0.85 {
				pairs = append(pairs, pair{t, i, o - d/10})
			}
		}
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		if a.value > b.value {
			return -1
		}
		if a.value < b.value {
			return 1
		}
		return 0
	})
	taken, used := map[*track]bool{}, make([]bool, len(boxes))
	for _, p := range pairs {
		if taken[p.t] || used[p.i] {
			continue
		}
		taken[p.t], used[p.i] = true, true
		p.t.see(boxes[p.i], now, k.zones)
	}
	for i, b := range boxes {
		if used[i] {
			continue
		}
		t := &track{group: group(b.Label), votes: map[string]float64{}, box: b.Box, start: b.Box, first: now, still: now, stillBox: b.Box, entered: map[string]time.Time{}}
		for j := range k.parked {
			if p := &k.parked[j]; p.group == t.group && overlap(p.box, b.Box) > 0.6 {
				t.known, p.seen = true, now
			}
		}
		t.see(b, now, k.zones)
		k.tracks = append(k.tracks, t)
	}
	k.tracks = slices.DeleteFunc(k.tracks, func(t *track) bool {
		if now.Sub(t.last) <= lost {
			return false
		}
		k.remember(t, now)
		if t.event != nil {
			ended = append(ended, t)
		}
		return true
	})
	for _, t := range k.tracks {
		// High-confidence sightings confirm on hit #2 (cutting latency in half) while still
		// rejecting single-frame glitches; lower-confidence detections still wait for hit #3.
		ready := t.hits >= 3 || (t.hits >= 2 && t.best.Score >= fastConfirmAt)
		if t.event != nil || ready && (t.moved || !t.known && !needsMove(t.label())) {
			live = append(live, t)
		}
	}
	return live, ended
}

// hasCandidate says whether an unconfirmed track is actively forming (keeps burst FPS on).
func (k *tracker) hasCandidate(now time.Time) bool {
	for _, t := range k.tracks {
		if t.event == nil && now.Sub(t.last) < time.Second && !t.known {
			return true
		}
	}
	return false
}

// hasSmallTrack says whether an active small/distant subject is being tracked.
func (k *tracker) hasSmallTrack(now time.Time) bool {
	for _, t := range k.tracks {
		if now.Sub(t.last) < 2*time.Second && (t.box[2] < 0.12 || t.box[3] < 0.18) {
			return true
		}
	}
	return false
}

// remember where something stood when it was seen last, such as a car that parked.
func (k *tracker) remember(t *track, now time.Time) {
	k.parked = slices.DeleteFunc(k.parked, func(p parked) bool {
		return now.Sub(p.seen) > remembered || p.group == t.group && overlap(p.box, t.box) > 0.6
	})
	if t.hits >= 3 && t.last.Sub(t.still) > 2*time.Second || t.known && !t.moved {
		k.parked = append(k.parked, parked{t.group, t.box, now})
	}
}

// end closes all tracks, because the camera or the detector went away.
func (k *tracker) end(now time.Time) (ended []*track) {
	for _, t := range k.tracks {
		k.remember(t, now)
		if t.event != nil {
			ended = append(ended, t)
		}
	}
	k.tracks = nil
	return ended
}

func (t *track) see(b detect.Box, now time.Time, zones []model.Zone) {
	prevBox, prevTime := t.box, t.last
	t.hits++
	t.last = now
	t.votes[b.Label] += b.Score
	// Boxes jump a bit from picture to picture.
	for i := range t.box {
		t.box[i] += (b.Box[i] - t.box[i]) * 0.6
	}
	if t.hits == 1 {
		t.box = b.Box
	} else if dt := now.Sub(prevTime).Seconds(); dt > 0.01 && dt < 2.0 {
		vx := ((t.box[0] + t.box[2]/2) - (prevBox[0] + prevBox[2]/2)) / dt
		vy := ((t.box[1] + t.box[3]/2) - (prevBox[1] + prevBox[3]/2)) / dt
		if t.hits == 2 {
			t.vx, t.vy = vx, vy
		} else {
			t.vx += (vx - t.vx) * 0.4
			t.vy += (vy - t.vy) * 0.4
		}
	}
	if movedFrom(t.stillBox, t.box) {
		t.still, t.stillBox = now, t.box
	}
	t.moved = t.moved || t.hits >= 2 && movedFrom(t.start, t.box)
	// A large object with a good score makes the best picture.
	value := func(b detect.Box) float64 { return b.Score * (0.3 + min(b.Box[2]*b.Box[3]*10, 1)) }
	if t.bestAt.IsZero() || value(b) > value(t.best)*1.1 {
		t.best, t.bestAt = b, now
	}
	feet := model.Point{b.Box[0] + b.Box[2]/2, b.Box[1] + b.Box[3]}
	for _, z := range zones {
		if len(z.Labels) > 0 && !slices.Contains(z.Labels, b.Label) || !inside(z.Area, model.Point{feet[0], min(feet[1], 0.999)}) {
			delete(t.entered, z.ID)
			continue
		}
		if _, ok := t.entered[z.ID]; !ok {
			t.entered[z.ID] = now
		}
		if now.Sub(t.entered[z.ID]).Seconds() >= z.MinSeconds && !slices.Contains(t.zones, z.Name) {
			t.zones = append(t.zones, z.Name)
		}
	}
}
