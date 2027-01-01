package watch

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/detect"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	"github.com/Kron00/jiris/internal/testcam"
)

func paint(width, height, level int) []byte {
	p := make([]byte, width*height*3)
	for i := range p {
		p[i] = byte(level + i*7%5) // a bit of noise
	}
	return p
}

func block(p []byte, width, x, y, size, level int) {
	for dy := range size {
		for dx := range size * 3 {
			p[((y+dy)*width+x)*3+dx] = byte(level)
		}
	}
}

func paintYUV(width, height, level int) []byte {
	ySize := width * height
	uvSize := (width / 2) * (height / 2)
	p := make([]byte, ySize+2*uvSize)
	for i := range ySize {
		p[i] = byte(level + i*7%5)
	}
	for i := ySize; i < len(p); i++ {
		p[i] = 128
	}
	return p
}

func rectYUV(p []byte, width, x, y, w, h, level int) {
	for dy := range h {
		row := p[(y+dy)*width+x:]
		for dx := range w {
			row[dx] = byte(level)
		}
	}
}

func TestMotion(t *testing.T) {
	settings := model.MotionSettings{Enabled: true, Sensitivity: 50, Masks: [][]model.Point{{{0, 0}, {0.5, 0}, {0.5, 1}, {0, 1}}}}
	m := newMotion(320, 180, settings)
	see := func(p []byte) bool { return m.look(p, 320*3) }
	for range 20 {
		if see(paint(320, 180, 60)) {
			t.Fatal("noise is not motion")
		}
	}
	moved := func(x int) (n int) {
		for i := range 6 {
			p := paint(320, 180, 60)
			block(p, 320, x+i*4, 80, 20, 200)
			if see(p) {
				n++
			}
		}
		return n
	}
	if n := moved(20); n != 0 {
		t.Fatal("motion under a mask counted", n)
	}
	if n := moved(200); n < 4 {
		t.Fatal("somebody walked by unseen", n)
	}
	for range 5 {
		if see(paint(320, 180, 160)) {
			t.Fatal("a lamp is not motion")
		}
	}
}

func TestMotionROIMultiCluster(t *testing.T) {
	m := newMotion(1280, 720, model.MotionSettings{Enabled: true, Sensitivity: 50})
	bg := paintYUV(1280, 720, 50)
	for range 10 {
		if mr := m.lookY(bg[:1280*720], 1280); mr.moved || mr.wake {
			t.Fatal("static background triggered motion")
		}
	}
	// Two widely separated moving subjects (e.g. swaying bush left + distant person right)
	// must stay two distinct compact ROIs instead of one giant full-frame bounding box.
	frame := paintYUV(1280, 720, 50)
	rectYUV(frame, 1280, 100, 300, 48, 64, 210)
	rectYUV(frame, 1280, 1020, 260, 32, 64, 210)
	mr := m.lookY(frame[:1280*720], 1280)
	if !mr.wake {
		t.Fatal("coherent motion should wake on frame 1")
	}
	if mr.moved {
		t.Fatal("sustained moved should still require streak >= 2")
	}
	if len(mr.blobs) != 2 {
		t.Fatalf("expected 2 separate motion blobs, got %d: %+v", len(mr.blobs), mr.blobs)
	}
	rois := roiRects(mr.blobs, 1280, 720, 320, 320)
	if len(rois) != 2 {
		t.Fatalf("expected 2 compact ROIs, got %d: %+v", len(rois), rois)
	}
	for _, r := range rois {
		if r.Dx() >= 1280*82/100 {
			t.Fatalf("ROI expanded too wide: %+v", r)
		}
	}
	// Second frame confirms sustained motion.
	mr2 := m.lookY(frame[:1280*720], 1280)
	if !mr2.moved {
		t.Fatal("second motion frame did not set moved=true")
	}
}

func TestRemapAndMergeClippedFragment(t *testing.T) {
	// Full frame detects a large person; ROI cuts across their torso (clipped on interior edge)
	// AND also finds a distant person missed by full frame.
	full := []detect.Box{
		{Label: "person", Score: 0.85, Box: [4]float64{0.10, 0.20, 0.25, 0.60}},
	}
	roi := image.Rect(200, 100, 560, 460) // on 1280x720: x=[0.156, 0.4375], y=[0.139, 0.639]
	roiBoxes := []detect.Box{
		// Clipped torso fragment touching left interior edge of crop (bx=0.0) -> overlaps full-frame person.
		{Label: "person", Score: 0.88, Box: [4]float64{0.0, 0.15, 0.45, 0.70}},
		// Small distant person cleanly inside the right side of the crop.
		{Label: "person", Score: 0.82, Box: [4]float64{0.65, 0.30, 0.15, 0.35}},
	}
	merged := remapAndMerge(full, []roiDetections{{roi: roi, boxes: roiBoxes}}, 1280, 720)
	if len(merged) != 2 {
		t.Fatalf("expected 2 merged persons (unclipped full + distant ROI), got %d: %+v", len(merged), merged)
	}
	// Verify full-frame person geometry survived intact and distant person mapped into [0.30..0.44].
	foundFull, foundDistant := false, false
	for _, d := range merged {
		if d.clipped {
			t.Fatalf("unexpected clipped detection survived: %+v", d)
		}
		if math.Abs(d.Box.Box[0]-0.10) < 0.01 && math.Abs(d.Box.Box[2]-0.25) < 0.01 {
			foundFull = true
		}
		if d.Box.Box[0] > 0.30 && d.Box.Box[0] < 0.40 && d.Box.Box[2] < 0.10 {
			foundDistant = true
		}
	}
	if !foundFull || !foundDistant {
		t.Fatalf("unexpected merged boxes: %+v", merged)
	}
}

func box(label string, score, x, y float64) detect.Box {
	return detect.Box{Label: label, Score: score, Box: [4]float64{x, y, 0.1, 0.2}}
}

func TestTracker(t *testing.T) {
	zone := model.Zone{ID: "z", Name: "Porch", Area: []model.Point{{0.5, 0}, {1, 0}, {1, 1}, {0.5, 1}}, Labels: []string{"person"}, MinSeconds: 1}
	k := &tracker{zones: []model.Zone{zone}}
	now := time.Now()
	step := func(boxes ...detect.Box) (live, ended []*track) {
		now = now.Add(200 * time.Millisecond)
		live, ended = k.add(boxes, now)
		for _, one := range live {
			if one.event == nil {
				one.event = &model.Event{}
			}
		}
		return live, ended
	}
	var live, ended []*track
	// A parked car and a person who walks past it into the zone.
	for i := range 30 {
		live, _ = step(box("car", 0.8, 0.1, 0.5), box("person", 0.7, 0.2+float64(i)*0.02, 0.3))
	}
	if len(live) != 1 || live[0].label() != "person" || len(live[0].zones) != 1 {
		t.Fatalf("only the person is news: %d %+v", len(live), live)
	}
	for range 25 {
		_, e := step(box("car", 0.8, 0.1, 0.5))
		ended = append(ended, e...)
	}
	if len(ended) != 1 {
		t.Fatal("the person left once:", len(ended))
	}
	// The detector says truck for the same car, and it drives away.
	for i := range 20 {
		label := []string{"car", "car", "truck"}[i%3]
		live, _ = step(box(label, 0.8, 0.1+float64(i)*0.03, 0.5))
	}
	if len(live) != 1 || live[0].label() != "car" {
		t.Fatalf("one car drove away: %+v", live)
	}
	// It stops, and later it is not news.
	for range 40 {
		step(box("car", 0.8, 0.67, 0.5))
	}
	for range 30 {
		step()
	}
	for range 10 {
		live, _ = step(box("car", 0.8, 0.67, 0.5))
	}
	if len(live) != 0 {
		t.Fatal("a parked car is news again")
	}
	// Two people at once stay two.
	for i := range 10 {
		live, _ = step(box("person", 0.7, 0.1+float64(i)*0.02, 0.1), box("person", 0.7, 0.8-float64(i)*0.02, 0.1))
	}
	if len(live) != 2 {
		t.Fatal(len(live))
	}
}

func TestTrackerFastConfirmAndOcclusion(t *testing.T) {
	k := &tracker{}
	now := time.Now()
	// Single-frame hallucination must never fire.
	live, _ := k.add([]detect.Box{box("person", 0.95, 0.1, 0.3)}, now)
	if len(live) != 0 {
		t.Fatalf("1-frame glitch fired: %+v", live)
	}
	// Second hit within 60ms (brief glare/flicker) must wait past fastConfirmAge.
	now = now.Add(60 * time.Millisecond)
	live, _ = k.add([]detect.Box{box("person", 0.85, 0.12, 0.3)}, now)
	if len(live) != 0 {
		t.Fatalf("sub-120ms 2-hit flicker should not confirm yet, got %d", len(live))
	}
	// Reset and verify a confident 2-hit sighting spanning >= 120ms confirms immediately.
	k = &tracker{}
	live, _ = k.add([]detect.Box{box("person", 0.85, 0.1, 0.3)}, now)
	if len(live) != 0 {
		t.Fatalf("1-frame glitch fired: %+v", live)
	}
	now = now.Add(140 * time.Millisecond)
	live, _ = k.add([]detect.Box{box("person", 0.85, 0.14, 0.3)}, now)
	if len(live) != 1 {
		t.Fatalf("high-confidence person spanning >= 120ms should confirm on hit #2, got %d", len(live))
	}
	ev := &model.Event{ID: "p1"}
	live[0].event = ev
	// Fast runner moves steadily, disappears behind a pillar for 240ms, and reappears ahead:
	// velocity prediction keeps it attached to the exact same track/event.
	now = now.Add(80 * time.Millisecond)
	k.add([]detect.Box{box("person", 0.85, 0.18, 0.3)}, now)
	now = now.Add(80 * time.Millisecond)
	k.add([]detect.Box{box("person", 0.85, 0.22, 0.3)}, now)
	// Occluded for 240ms (3 missed frames).
	now = now.Add(240 * time.Millisecond)
	live, _ = k.add([]detect.Box{box("person", 0.85, 0.34, 0.3)}, now)
	if len(live) != 1 || live[0].event != ev {
		t.Fatalf("track split across short occlusion: %+v", live)
	}
}

func TestRemapAndMergeNestedBoxes(t *testing.T) {
	// Tight inner person box nested inside a looser full-body box (IoU ~0.44 < 0.55,
	// containment = 1.0 > 0.85, area ratio ~0.44 >= 0.20) must collapse into one detection.
	full := []detect.Box{
		{Label: "person", Score: 0.72, Box: [4]float64{0.40, 0.20, 0.12, 0.30}},
	}
	roi := image.Rect(400, 80, 760, 440) // 1280x720
	// Inner box mapped into [0.42, 0.24, 0.08, 0.20] (completely inside full box, unclipped).
	roiBoxes := []detect.Box{
		{Label: "person", Score: 0.86, Box: [4]float64{
			(0.42*1280 - 400) / 360,
			(0.24*720 - 80) / 360,
			(0.08 * 1280) / 360,
			(0.20 * 720) / 360,
		}},
	}
	merged := remapAndMerge(full, []roiDetections{{roi: roi, boxes: roiBoxes}}, 1280, 720)
	if len(merged) != 1 {
		t.Fatalf("expected nested person boxes to collapse into 1, got %d: %+v", len(merged), merged)
	}
	if merged[0].Score < 0.85 {
		t.Fatalf("expected merged box to retain stronger score, got %.2f", merged[0].Score)
	}

	// Distinct small distant person in front of a huge foreground person (area ratio < 0.20) stays separate.
	fullTwo := []detect.Box{
		{Label: "person", Score: 0.90, Box: [4]float64{0.10, 0.10, 0.40, 0.80}}, // area 0.32
	}
	roiTwo := image.Rect(200, 200, 560, 560)
	roiSmall := []detect.Box{
		{Label: "person", Score: 0.80, Box: [4]float64{0.30, 0.30, 0.12, 0.24}}, // mapped area ~0.004 (ratio ~0.013)
	}
	mergedTwo := remapAndMerge(fullTwo, []roiDetections{{roi: roiTwo, boxes: roiSmall}}, 1280, 720)
	if len(mergedTwo) != 2 {
		t.Fatalf("distinct small person in front of large person should stay 2, got %d: %+v", len(mergedTwo), mergedTwo)
	}
}

func TestWalkerPastParkedCarNoFalseCarEvent(t *testing.T) {
	// Parked car sits at [0.10, 0.40, 0.45, 0.40] on a 1280x720 frame.
	// As a walker moves left-to-right, the motion ROI crop slides across the parked car,
	// producing clipped car fragments that shift and grow with the crop border.
	parkedCar := detect.Box{Label: "car", Score: 0.62, Box: [4]float64{0.10, 0.40, 0.45, 0.40}}

	t.Run("full_frame_lower_score_than_clipped_crop", func(t *testing.T) {
		k := &tracker{}
		now := time.Now()
		for i := range 15 {
			now = now.Add(150 * time.Millisecond)
			// Crop slides right across the parked car (1280x720).
			x0 := 160 + i*32
			roi := image.Rect(x0, 200, x0+360, 560)
			// Clipped fragment touching left interior edge of crop, scoring much higher (0.90 vs 0.62).
			cropCar := detect.Box{Label: "car", Score: 0.90, Box: [4]float64{0.0, 0.24, 0.55, 0.70}}
			cropWalker := detect.Box{Label: "person", Score: 0.85, Box: [4]float64{0.55, 0.25, 0.15, 0.45}}
			dets := remapAndMerge([]detect.Box{parkedCar}, []roiDetections{{roi: roi, boxes: []detect.Box{cropCar, cropWalker}}}, 1280, 720)
			live, _ := k.addDetections(dets, now)
			for _, tr := range live {
				if tr.event == nil {
					tr.event = &model.Event{Label: tr.label()}
				}
				if tr.label() == "car" {
					t.Fatalf("frame %d: false car event fired when crop scored higher than full-frame: %+v", i, tr)
				}
			}
		}
	})

	t.Run("full_frame_misses_parked_car", func(t *testing.T) {
		k := &tracker{}
		now := time.Now()
		for i := range 15 {
			now = now.Add(150 * time.Millisecond)
			x0 := 160 + i*32
			roi := image.Rect(x0, 200, x0+360, 560)
			// Full-frame misses the car completely; only the sliding clipped crop fragment sees it.
			cropCar := detect.Box{Label: "car", Score: 0.90, Box: [4]float64{0.0, 0.24, 0.55, 0.70}}
			dets := remapAndMerge(nil, []roiDetections{{roi: roi, boxes: []detect.Box{cropCar}}}, 1280, 720)
			if len(dets) != 1 || !dets[0].clipped {
				t.Fatalf("frame %d: expected surviving clipped detection, got %+v", i, dets)
			}
			live, _ := k.addDetections(dets, now)
			for _, tr := range live {
				if tr.label() == "car" {
					t.Fatalf("frame %d: false car event fired from clipped crop fragments: %+v", i, tr)
				}
			}
		}
	})

	t.Run("intermittent_full_frame_miss_with_clipped_crop", func(t *testing.T) {
		k := &tracker{}
		now := time.Now()
		for i := range 15 {
			now = now.Add(150 * time.Millisecond)
			x0 := 200 + i*24
			roi := image.Rect(x0, 200, x0+360, 560)
			cropCar := detect.Box{Label: "car", Score: 0.88, Box: [4]float64{0.0, 0.24, 0.50, 0.70}}
			var full []detect.Box
			if i < 2 || i >= 10 {
				full = []detect.Box{parkedCar}
			}
			dets := remapAndMerge(full, []roiDetections{{roi: roi, boxes: []detect.Box{cropCar}}}, 1280, 720)
			live, _ := k.addDetections(dets, now)
			for _, tr := range live {
				if tr.label() == "car" {
					t.Fatalf("frame %d: clipped frames pulled parked car track into false event: %+v", i, tr)
				}
			}
		}
	})

	t.Run("neighboring_fixed_cars_fluctuating_crop_scores", func(t *testing.T) {
		// Two neighbouring stationary cars whose unclipped crop detections fluctuate across
		// min_score=0.60 as the sliding crop passes, while one weak full-frame car hovers at 0.58.
		// Crop vehicle boxes must neither transfer score to lift 0.58 over 0.60 nor move/start tracks.
		k := &tracker{}
		now := time.Now()
		weakFullCarA := detect.Box{Label: "car", Score: 0.58, Box: [4]float64{0.18, 0.42, 0.16, 0.22}}
		for i := range 20 {
			now = now.Add(150 * time.Millisecond)
			x0 := 100 + i*24
			roi := image.Rect(x0, 180, x0+440, 620)
			// Unclipped crop boxes (well inside the 5% margin) for two adjacent parked cars
			// whose scores oscillate above and below min_score=0.60.
			var cropBoxes []detect.Box
			if i%2 == 0 {
				cropBoxes = append(cropBoxes, detect.Box{Label: "car", Score: 0.74, Box: [4]float64{0.18, 0.26, 0.36, 0.36}})
				cropBoxes = append(cropBoxes, detect.Box{Label: "car", Score: 0.54, Box: [4]float64{0.46, 0.28, 0.34, 0.34}})
			} else {
				cropBoxes = append(cropBoxes, detect.Box{Label: "car", Score: 0.52, Box: [4]float64{0.18, 0.26, 0.36, 0.36}})
				cropBoxes = append(cropBoxes, detect.Box{Label: "car", Score: 0.78, Box: [4]float64{0.46, 0.28, 0.34, 0.34}})
			}
			dets := remapAndMerge([]detect.Box{weakFullCarA}, []roiDetections{{roi: roi, boxes: cropBoxes}}, 1280, 720)
			// Apply default min_score=0.60 filter just like look.found().
			filtered := dets[:0]
			for _, d := range dets {
				if d.Score >= 0.60 {
					filtered = append(filtered, d)
				}
			}
			live, _ := k.addDetections(filtered, now)
			for _, tr := range live {
				if tr.label() == "car" {
					t.Fatalf("frame %d: fluctuating crop vehicle scores fired false car event: %+v", i, tr)
				}
			}
		}
	})

	t.Run("overlapping_fixed_full_frame_cars_swapping_scores", func(t *testing.T) {
		// Two overlapping stationary full-frame cars (one nested >85% inside a larger rear/side car
		// with IoU < 0.55) whose scores swap 0.72/0.70 <-> 0.71/0.74 must NOT collapse into one
		// jumping box that triggers a false moving-car event.
		k := &tracker{}
		now := time.Now()
		bigCar := [4]float64{0.20, 0.35, 0.30, 0.30}   // area 0.090
		innerCar := [4]float64{0.22, 0.42, 0.20, 0.20} // area 0.040, IoU 0.44, containment 1.0
		roi := image.Rect(640, 180, 1000, 540)         // unrelated motion ROI on the right
		for i := range 20 {
			now = now.Add(150 * time.Millisecond)
			sBig, sInner := 0.72, 0.70
			if i%2 == 1 {
				sBig, sInner = 0.71, 0.74
			}
			full := []detect.Box{
				{Label: "car", Score: sBig, Box: bigCar},
				{Label: "car", Score: sInner, Box: innerCar},
			}
			dets := remapAndMerge(full, []roiDetections{{roi: roi, boxes: nil}}, 1280, 720)
			if len(dets) != 2 {
				t.Fatalf("frame %d: overlapping full-frame cars collapsed to %d: %+v", i, len(dets), dets)
			}
			live, _ := k.addDetections(dets, now)
			for _, tr := range live {
				if tr.label() == "car" {
					t.Fatalf("frame %d: swapping full-frame car scores fired false car event: %+v", i, tr)
				}
			}
		}
	})
}

// fixedCarDetector returns one stationary parked car on every full-frame request and counts all calls.
func fixedCarDetector(t *testing.T, path string) (calls *atomic.Int32) {
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	calls = &atomic.Int32{}
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		t.Cleanup(func() { conn.Close() })
		fmt.Fprintln(conn, `{"active":"cpu","model":"dfine-n-640","width":640,"height":640,"labels":["person","car"],"detectors":[{"id":"cpu:0","kind":"cpu","name":"Fake CPU","state":"ready","problem":null,"ms":30}]}`)
		r := bufio.NewReader(conn)
		var buf []byte
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var in struct {
				ID            *uint64
				Width, Height int
			}
			if json.Unmarshal(line, &in) != nil || in.ID == nil {
				continue
			}
			need := in.Width * in.Height * 3
			if len(buf) < need {
				buf = make([]byte, need)
			}
			if _, err := io.ReadFull(r, buf[:need]); err != nil {
				return
			}
			calls.Add(1)
			fmt.Fprintf(conn, `{"id":%d,"ms":30,"boxes":[{"label":"car","score":0.85,"box":[0.15,0.45,0.35,0.30]}]}`+"\n", *in.ID)
		}
	}()
	return calls
}

// TestParkedCarStopsDetecting reproduces 1s of motion followed by a completely still scene
// containing (a) a brand-new parked car and (b) an already-known parked car, asserting that
// detector calls drop to 0 once the bounded linger/candidate window ends (never looping forever).
func TestParkedCarStopsDetecting(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "jiris.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sockPath := filepath.Join(dir, "detect.sock")
	calls := fixedCarDetector(t, sockPath)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := &detect.Client{Path: sockPath}
	go client.Run(ctx)
	for client.Status().Active == "" {
		time.Sleep(5 * time.Millisecond)
	}

	mgr := &cameras.Manager{Store: db, Folder: t.TempDir()}
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var carEvents atomic.Int32
	w := &Watcher{
		Store:    db,
		Cameras:  mgr,
		Detector: client,
		Folder:   filepath.Join(dir, "events"),
		Notify: func(kind string, e model.Event) {
			if e.Label == "car" {
				carEvents.Add(1)
			}
		},
	}
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}

	c := model.NewCamera("cam1")
	c.Record.Mode = "off"
	l := newLook(w, c, frame{width: 640, height: 360, high: 360})
	defer func() {
		l.close()
		w.Wait()
	}()

	bg := paintYUV(640, 360, 60)
	now := time.Now()
	// Warm up motion background.
	for range 8 {
		now = now.Add(200 * time.Millisecond)
		l.pictureYUV(ctx, bg, now)
	}
	waitIdle := func() {
		for range 200 {
			l.slotMu.Lock()
			busy := l.running || l.hasNext
			l.slotMu.Unlock()
			if !busy {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}

	// Phase A: 1 second of motion, then completely still scene with a NEW parked car.
	for i := range 10 {
		now = now.Add(100 * time.Millisecond)
		p := paintYUV(640, 360, 60)
		rectYUV(p, 640, 80+i*12, 120, 60, 80, 210)
		l.pictureYUV(ctx, p, now)
		waitIdle()
	}
	// Advance through the 3s linger window + 1s margin while completely still.
	for range 45 {
		now = now.Add(100 * time.Millisecond)
		l.pictureYUV(ctx, bg, now)
		waitIdle()
	}
	if calls.Load() == 0 {
		t.Fatal("expected detector to run during initial motion")
	}
	// Still for 6 more seconds: detector calls must be 0, and parked car gets remembered after lost=4s.
	beforeStillA := calls.Load()
	for range 60 {
		now = now.Add(100 * time.Millisecond)
		l.pictureYUV(ctx, bg, now)
		waitIdle()
	}
	if got := calls.Load() - beforeStillA; got != 0 {
		t.Fatalf("new parked car kept detector running during still scene: %d calls", got)
	}
	l.mutex.Lock()
	parkedCount := len(l.tracker.parked)
	l.mutex.Unlock()
	if parkedCount != 1 {
		t.Fatalf("expected parked car to be remembered once idle, got %d parked entries", parkedCount)
	}

	// Phase B: 1 second of motion with ALREADY-KNOWN parked car, then still scene.
	for i := range 10 {
		now = now.Add(100 * time.Millisecond)
		p := paintYUV(640, 360, 60)
		rectYUV(p, 640, 200+i*12, 120, 60, 80, 210)
		l.pictureYUV(ctx, p, now)
		waitIdle()
	}
	// Advance past EMA background decay (~1.2s at 5 FPS) + 3s linger window.
	for range 55 {
		now = now.Add(100 * time.Millisecond)
		l.pictureYUV(ctx, bg, now)
		waitIdle()
	}
	// Still for 6 more seconds: detector calls must be 0!
	beforeStillB := calls.Load()
	for range 60 {
		now = now.Add(100 * time.Millisecond)
		l.pictureYUV(ctx, bg, now)
		waitIdle()
	}
	if got := calls.Load() - beforeStillB; got != 0 {
		t.Fatalf("known parked car kept detector running during still scene: %d calls", got)
	}
	if got := carEvents.Load(); got != 0 {
		t.Fatalf("parked car fired %d false events", got)
	}
}

func TestABoxStaysInThePicture(t *testing.T) {
	if b, ok := tidy([4]float64{-0.25, 0.5, 0.5, 0.75}); !ok || b != [4]float64{0, 0.5, 0.25, 0.5} {
		t.Fatal(b)
	}
	if _, ok := tidy([4]float64{1.1, 0, 0.5, 0.1}); ok {
		t.Fatal("a box outside of the picture")
	}
}

// isTestSrc2FullFrame distinguishes the full testsrc2 picture (red bottom-left + cyan top-right)
// from interior motion-ROI crops so the pixel-blind fake detector does not invent phantom people
// inside cropped test-pattern widgets.
func isTestSrc2FullFrame(rgb []byte, w, h int) bool {
	if len(rgb) < w*h*3 {
		return false
	}
	tr := (2*w + (w - 3)) * 3
	bl := ((h-3)*w + 2) * 3
	return rgb[tr] < 80 && rgb[tr+1] > 180 && rgb[tr+2] > 180 &&
		rgb[bl] > 180 && rgb[bl+1] < 80 && rgb[bl+2] < 80
}

// fakeDetector finds a person who walks through the picture.
func fakeDetector(t *testing.T, path string) (pictures *atomic.Int32) {
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	pictures = &atomic.Int32{}
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		t.Cleanup(func() { conn.Close() })
		fmt.Fprintln(conn, `{"active":"cpu","model":"fake","width":300,"height":300,"labels":["person"],"detectors":[{"id":"cpu","kind":"cpu","name":"Fake","state":"ready","problem":null,"ms":1}]}`)
		r := bufio.NewReader(conn)
		var buf []byte
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var in struct {
				ID            *uint64
				Width, Height int
			}
			if json.Unmarshal(line, &in) != nil || in.ID == nil {
				continue
			}
			need := in.Width * in.Height * 3
			if len(buf) < need {
				buf = make([]byte, need)
			}
			if _, err := io.ReadFull(r, buf[:need]); err != nil {
				return
			}
			if !isTestSrc2FullFrame(buf[:need], in.Width, in.Height) {
				fmt.Fprintf(conn, `{"id":%d,"ms":1,"boxes":[]}`+"\n", *in.ID)
				continue
			}
			n := pictures.Add(1)
			fmt.Fprintf(conn, `{"id":%d,"ms":1,"boxes":[{"label":"person","score":0.9,"box":[%f,0.4,0.1,0.3]},{"label":"dog","score":0.2,"box":[0.1,0.4,0.1,0.1]}]}`+"\n", *in.ID, 0.05+float64(n%40)*0.02)
		}
	}()
	return pictures
}

// pixelAwareDetector behaves like a Coral 320x320 detector: it finds a bright person silhouette
// ONLY when the bright patch in the received 320x320 image is large enough (>= minW x minH pixels),
// proving that full-frame squishing misses distant people while motion-guided ROI crops catch them.
func pixelAwareDetector(t *testing.T, path string, minW, minH int) (calls *atomic.Int32) {
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	calls = &atomic.Int32{}
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		t.Cleanup(func() { conn.Close() })
		fmt.Fprintln(conn, `{"active":"coral_usb","model":"mobiledet-320","width":320,"height":320,"labels":["person"],"detectors":[{"id":"coral_usb:0","kind":"coral_usb","name":"Fake Coral","state":"ready","problem":null,"ms":10}]}`)
		r := bufio.NewReader(conn)
		buf := make([]byte, 320*320*3)
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var in struct {
				ID            *uint64
				Width, Height int
			}
			if json.Unmarshal(line, &in) != nil || in.ID == nil {
				continue
			}
			need := in.Width * in.Height * 3
			if len(buf) < need {
				buf = make([]byte, need)
			}
			if _, err := io.ReadFull(r, buf[:need]); err != nil {
				return
			}
			calls.Add(1)
			minX, minY, maxX, maxY := in.Width, in.Height, -1, -1
			for y := range in.Height {
				row := buf[y*in.Width*3:]
				for x := range in.Width {
					if row[x*3] > 160 {
						minX, minY = min(minX, x), min(minY, y)
						maxX, maxY = max(maxX, x), max(maxY, y)
					}
				}
			}
			bw, bh := maxX-minX+1, maxY-minY+1
			if maxX >= 0 && bw >= minW && bh >= minH {
				fmt.Fprintf(conn, `{"id":%d,"ms":10,"boxes":[{"label":"person","score":0.88,"box":[%.4f,%.4f,%.4f,%.4f]}]}`+"\n",
					*in.ID, float64(minX)/float64(in.Width), float64(minY)/float64(in.Height),
					float64(bw)/float64(in.Width), float64(bh)/float64(in.Height))
			} else {
				fmt.Fprintf(conn, `{"id":%d,"ms":10,"boxes":[]}`+"\n", *in.ID)
			}
		}
	}()
	return calls
}

// seen collects the events of a real camera stream for some seconds.
func seen(t *testing.T, detector bool, change func(*model.Camera), length time.Duration) (map[string][]model.Event, *Watcher, *store.Store) {
	db, err := store.Open(filepath.Join(t.TempDir(), "jiris.db"))
	if err != nil {
		t.Fatal(err)
	}
	cam := testcam.StartWith(t, "libx264", "pcm_mulaw", "testsrc2=size=640x360:rate=10")
	ctx, cancel := context.WithCancel(context.Background())
	m := &cameras.Manager{Store: db, Folder: t.TempDir()}
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c := model.NewCamera("cam1")
	c.Name, c.Username, c.Password, c.Main = "Yard", testcam.Username, testcam.Password, model.Stream{URL: cam.URL, Transport: "tcp"}
	change(&c)
	var mutex sync.Mutex
	events := map[string][]model.Event{}
	w := &Watcher{Store: db, Cameras: m, Folder: filepath.Join(t.TempDir(), "events"), Notify: func(kind string, e model.Event) {
		mutex.Lock()
		defer mutex.Unlock()
		events[kind] = append(events[kind], e)
	}}
	if detector {
		path := filepath.Join(t.TempDir(), "detect.sock")
		fakeDetector(t, path)
		w.Detector = &detect.Client{Path: path, Order: func() ([]string, string) { return []string{"cpu"}, "" }}
		go w.Detector.Run(ctx)
		for w.Detector.Status().Active == "" {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	m.Apply(c)
	w.Apply(c)
	time.Sleep(length)
	cancel()
	w.Wait()
	m.Wait()
	t.Cleanup(func() { db.Close() })
	mutex.Lock()
	defer mutex.Unlock()
	return events, w, db
}

func TestAPersonBecomesOneEventWithASharpPicture(t *testing.T) {
	t.Parallel()
	events, w, db := seen(t, true, func(*model.Camera) {}, 11*time.Second)
	if len(events["started"]) == 0 || len(events["started"]) > 2 || len(events["ended"]) != len(events["started"]) {
		t.Fatalf("%+v", events)
	}
	e := events["ended"][0]
	if e.Label != "person" || e.Score != 0.9 || !e.HasRecording || len(e.Box) != 4 || e.EndedAt == nil || e.EndedAt.Sub(e.StartedAt) < 2*time.Second {
		t.Fatalf("%+v", e)
	}
	list, err := db.Events(t.Context(), store.EventFilter{Labels: []string{"person"}, Limit: 10})
	if err != nil || len(list) != len(events["started"]) {
		t.Fatal(list, err)
	}
	file, err := os.Open(w.Picture(e.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if size, err := jpeg.DecodeConfig(file); err != nil || size.Width != 640 {
		t.Fatal("not the sharp picture", size.Width, err)
	}
	if BoxOf(file) == "" {
		t.Fatal("the picture has no box")
	}
	if n, _ := db.Motion(t.Context(), "cam1", time.Now().Add(-time.Minute), time.Now()); len(n) != 1 {
		t.Fatal("no motion on the timeline", n)
	}
}

func TestWithoutADetectorThereIsMotion(t *testing.T) {
	t.Parallel()
	events, _, _ := seen(t, false, func(*model.Camera) {}, 7*time.Second)
	if len(events["started"]) != 1 || events["started"][0].Label != "motion" || len(events["ended"]) != 1 {
		t.Fatalf("%+v", events)
	}
}

// TestMotionROICatchesDistantPerson proves end-to-end that a tiny distant person (24x48 px on
// 1280x720 = 6x21 px when squished to 320x320) is missed on full-frame Coral input yet caught
// immediately via our motion-guided ROI crop with accurate remapped full-frame coordinates.
func TestMotionROICatchesDistantPerson(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "jiris.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sockPath := filepath.Join(dir, "detect.sock")
	// Require >= 16x32 pixels in 320x320 input: full-frame gives 6x21 (missed!), ROI crop gives ~32x64 (caught!).
	pixelAwareDetector(t, sockPath, 16, 32)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := &detect.Client{Path: sockPath}
	go client.Run(ctx)
	for client.Status().Active == "" {
		time.Sleep(5 * time.Millisecond)
	}

	mgr := &cameras.Manager{Store: db, Folder: t.TempDir()}
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var started []model.Event
	var firstAt time.Time
	var thumbReady bool
	w := &Watcher{
		Store:    db,
		Cameras:  mgr,
		Detector: client,
		Folder:   filepath.Join(dir, "events"),
	}
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w.Notify = func(kind string, e model.Event) {
		if kind == "started" {
			mu.Lock()
			if firstAt.IsZero() {
				firstAt = time.Now()
				_, err := os.Stat(w.Picture(e.ID))
				thumbReady = err == nil
			}
			started = append(started, e)
			mu.Unlock()
		}
	}

	c := model.NewCamera("cam1")
	c.Record.Mode = "off"
	f := frame{width: 1280, height: 720, high: 720}
	l := newLook(w, c, f)
	defer func() {
		l.close()
		w.Wait()
	}()

	bg := paintYUV(1280, 720, 50)
	base := time.Now().Add(-3 * time.Second)
	for i := range 8 {
		l.pictureYUV(ctx, bg, base.Add(time.Duration(i)*200*time.Millisecond))
	}

	// Distant person (24x48 px at x=880, y=300) walks slowly right at 15 FPS.
	appeared := time.Now()
	for i := range 30 {
		p := paintYUV(1280, 720, 50)
		rectYUV(p, 1280, 880+i*4, 300, 24, 48, 220)
		l.pictureYUV(ctx, p, time.Now())
		mu.Lock()
		done := len(started) > 0
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(67 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(started) == 0 {
		t.Fatal("distant person was not detected via motion ROI")
	}
	latency := firstAt.Sub(appeared)
	t.Logf("distant-person first-frame-to-Notify(started): %v (thumb ready: %v, box: %v)", latency, thumbReady, started[0].Box)
	if !thumbReady {
		t.Fatal("event thumbnail was not ready when Notify(started) fired")
	}
	if latency > 500*time.Millisecond {
		t.Fatalf("first-person latency too slow: %v", latency)
	}
	// Expected normalized position around x ≈ 880/1280 = 0.6875, y ≈ 300/720 = 0.4167.
	b := started[0].Box
	if len(b) != 4 || b[0] < 0.64 || b[0] > 0.76 || b[1] < 0.36 || b[1] > 0.48 {
		t.Fatalf("remapped distant person box out of expected range: %v", b)
	}
}

func BenchmarkMotionLookY320x320(b *testing.B)  { benchmarkMotionLookY(b, 320, 320) }
func BenchmarkMotionLookY640x360(b *testing.B)  { benchmarkMotionLookY(b, 640, 360) }
func BenchmarkMotionLookY960x540(b *testing.B)  { benchmarkMotionLookY(b, 960, 540) }
func BenchmarkMotionLookY1280x720(b *testing.B) { benchmarkMotionLookY(b, 1280, 720) }

func benchmarkMotionLookY(b *testing.B, w, h int) {
	m := newMotion(w, h, model.MotionSettings{Enabled: true, Sensitivity: 50})
	p1 := paintYUV(w, h, 60)
	p2 := paintYUV(w, h, 60)
	rectYUV(p2, w, w/2, h/2, 32, 48, 200)
	for range 10 {
		m.lookY(p1[:w*h], w)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		if i%2 == 0 {
			m.lookY(p2[:w*h], w)
		} else {
			m.lookY(p1[:w*h], w)
		}
	}
}

func BenchmarkCropYUVToRGB320(b *testing.B) {
	yuv := paintYUV(1280, 720, 110)
	dst := make([]byte, 320*320*3)
	roi := image.Rect(400, 200, 720, 520)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = cropYUVToRGB(yuv, 1280, 720, roi, 320, 320, dst)
	}
}

func BenchmarkCropYUVToRGB640(b *testing.B) {
	yuv := paintYUV(1280, 720, 110)
	dst := make([]byte, 640*640*3)
	roi := image.Rect(0, 0, 1280, 720)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dst = cropYUVToRGB(yuv, 1280, 720, roi, 640, 640, dst)
	}
}

func BenchmarkEncodeYUVThumbnail640x360(b *testing.B) {
	yuv := paintYUV(640, 360, 120)
	box := [4]float64{0.2, 0.2, 0.1, 0.3}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_ = encodeYUVThumbnail(yuv, 640, 360, 360, box)
	}
}
