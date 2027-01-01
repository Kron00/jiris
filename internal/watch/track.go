package watch

import (
	"math"
	"slices"
	"time"

	"github.com/Kron00/jiris/internal/detect"
	"github.com/Kron00/jiris/internal/model"
)

const (
	lost           = 4 * time.Second // without a detection for this long, an object is gone
	remembered     = 24 * time.Hour
	fastConfirmAt  = 0.75                   // confident score that can confirm in 2 frames instead of 3
	fastConfirmAge = 120 * time.Millisecond // minimum persistence on 2-hit fast confirm to reject sub-100ms flicker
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
	group         string
	votes         map[string]float64 // label to the sum of its scores
	box, start    [4]float64
	vx, vy        float64 // smoothed center velocity (normalized units / second)
	hits          int
	unclippedHits int
	first, last   time.Time
	still         time.Time // since when it has not moved
	stillBox      [4]float64
	known         bool // it stood here before
	moved         bool
	best          detect.Box
	bestAt        time.Time
	entered       map[string]time.Time // zone ID to when
	zones         []string
	event         *model.Event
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
	if t.unclippedHits < 2 {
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

// add takes unclipped objects of one picture. It returns the tracks that are an event now, and those that ended.
func (k *tracker) add(boxes []detect.Box, now time.Time) (live, ended []*track) {
	dets := make([]detection, len(boxes))
	for i, b := range boxes {
		dets[i] = detection{Box: b}
	}
	return k.addDetections(dets, now)
}

// addDetections takes detections (including crop-clipped flags) of one picture and updates tracks.
func (k *tracker) addDetections(dets []detection, now time.Time) (live, ended []*track) {
	type pair struct {
		t     *track
		i     int
		value float64
	}
	var pairs []pair
	for _, t := range k.tracks {
		pred := t.predicted(now)
		for i, d := range dets {
			if group(d.Label) != t.group {
				continue
			}
			// Crop vehicle boxes may only keep an already-live moving vehicle event alive;
			// they never touch parked/unconfirmed vehicle tracks.
			if d.clipped && needsMove(d.Label) && t.event == nil {
				continue
			}
			// Match against both last position and velocity-predicted position so sudden stops
			// and fast sprints both stay linked.
			o := max(overlap(t.box, d.Box.Box), overlap(pred, d.Box.Box))
			dist := min(distance(t.box, d.Box.Box), distance(pred, d.Box.Box))
			if o > 0.15 || dist < 0.85 {
				pairs = append(pairs, pair{t, i, o - dist/10})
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
	taken, used := map[*track]bool{}, make([]bool, len(dets))
	for _, p := range pairs {
		if taken[p.t] || used[p.i] {
			continue
		}
		taken[p.t], used[p.i] = true, true
		p.t.see(dets[p.i], now, k.zones)
	}
	for i, d := range dets {
		if used[i] || (d.clipped && needsMove(d.Label)) {
			continue
		}
		t := &track{group: group(d.Label), votes: map[string]float64{}, box: d.Box.Box, start: d.Box.Box, first: now, still: now, stillBox: d.Box.Box, entered: map[string]time.Time{}}
		for j := range k.parked {
			if p := &k.parked[j]; p.group == t.group && overlap(p.box, d.Box.Box) > 0.6 {
				t.known, p.seen = true, now
			}
		}
		t.see(d, now, k.zones)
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
		// Confident sightings spanning >= fastConfirmAge confirm on hit #2 while still rejecting
		// single-frame glitches and sub-100ms flicker; lower-confidence detections wait for hit #3.
		// Vehicles and known stationary objects also require real unclipped movement (t.moved).
		ready := t.hits >= 3 || (t.hits >= 2 && t.best.Score >= fastConfirmAt && now.Sub(t.first) >= fastConfirmAge)
		if t.event != nil || ready && (t.moved || !t.known && !needsMove(t.label())) {
			live = append(live, t)
		}
	}
	return live, ended
}

// isCandidate says whether a newly forming, unconfirmed track should keep burst detection active.
// Bounded to 2 seconds from first sighting and excluded for known parked objects and crop-only
// vehicle sightings so stationary vehicles cannot keep the detector spinning after motion stops.
func isCandidate(t *track, now time.Time) bool {
	if t.event != nil || t.known || now.Sub(t.last) >= time.Second || now.Sub(t.first) >= 2*time.Second {
		return false
	}
	if needsMove(t.label()) && t.unclippedHits == 0 {
		return false
	}
	return true
}

// hasCandidate says whether an unconfirmed track is actively forming (keeps burst FPS on).
func (k *tracker) hasCandidate(now time.Time) bool {
	for _, t := range k.tracks {
		if isCandidate(t, now) {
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
	if t.unclippedHits >= 3 && t.last.Sub(t.still) > 2*time.Second || t.known && !t.moved {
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

func (t *track) see(det detection, now time.Time, zones []model.Zone) {
	b := det.Box
	if det.clipped {
		t.last = now
		// Once we have a true unclipped position for this object, never pull its geometry,
		// start box, or moved state toward a crop-edge fragment (e.g. a crop sliding past
		// a parked car while a person walks by).
		if t.unclippedHits > 0 {
			return
		}
		t.hits++
		t.votes[b.Label] += b.Score
		if t.hits == 1 {
			t.box = b.Box
		} else {
			for i := range t.box {
				t.box[i] += (b.Box[i] - t.box[i]) * 0.6
			}
		}
		value := func(b detect.Box) float64 { return b.Score * (0.3 + min(b.Box[2]*b.Box[3]*10, 1)) }
		if t.bestAt.IsZero() || value(b) > value(t.best)*1.1 {
			t.best, t.bestAt = b, now
		}
		t.updateZones(b, now, zones)
		return
	}

	prevBox, prevTime := t.box, t.last
	t.hits++
	t.unclippedHits++
	t.last = now
	t.votes[b.Label] += b.Score
	if t.unclippedHits == 1 {
		// Anchor movement and geometry on the first true unclipped sighting, never a prior clipped edge.
		t.box, t.start, t.stillBox, t.still = b.Box, b.Box, b.Box, now
		t.vx, t.vy = 0, 0
	} else {
		// Boxes jump a bit from picture to picture.
		for i := range t.box {
			t.box[i] += (b.Box[i] - t.box[i]) * 0.6
		}
		if dt := now.Sub(prevTime).Seconds(); dt > 0.01 && dt < 2.0 {
			vx := ((t.box[0] + t.box[2]/2) - (prevBox[0] + prevBox[2]/2)) / dt
			vy := ((t.box[1] + t.box[3]/2) - (prevBox[1] + prevBox[3]/2)) / dt
			if t.unclippedHits == 2 {
				t.vx, t.vy = vx, vy
			} else {
				t.vx += (vx - t.vx) * 0.4
				t.vy += (vy - t.vy) * 0.4
			}
		}
	}
	if movedFrom(t.stillBox, t.box) {
		t.still, t.stillBox = now, t.box
	}
	t.moved = t.moved || t.unclippedHits >= 2 && movedFrom(t.start, t.box)
	// A large object with a good score makes the best picture.
	value := func(b detect.Box) float64 { return b.Score * (0.3 + min(b.Box[2]*b.Box[3]*10, 1)) }
	if t.bestAt.IsZero() || value(b) > value(t.best)*1.1 {
		t.best, t.bestAt = b, now
	}
	t.updateZones(b, now, zones)
}

func (t *track) updateZones(b detect.Box, now time.Time, zones []model.Zone) {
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
