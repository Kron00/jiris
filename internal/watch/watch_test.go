package watch

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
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

func TestFit(t *testing.T) {
	f := fit(320, 320, 3840, 2160)
	if f.w != 320 || f.h != 180 || f.y != 70 {
		t.Fatalf("%+v", f)
	}
	b, ok := f.inCamera([4]float64{0, 70.0 / 320, 1, 180.0 / 320})
	if !ok || b[0] != 0 || b[1] > 0.001 || b[3] < 0.999 {
		t.Fatal(b)
	}
	if _, ok := f.inCamera([4]float64{0, 0, 1, 0.1}); ok {
		t.Fatal("a box in the black border")
	}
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
			if _, err := io.CopyN(io.Discard, r, int64(in.Width*in.Height*3)); err != nil {
				return
			}
			n := pictures.Add(1)
			fmt.Fprintf(conn, `{"id":%d,"ms":1,"boxes":[{"label":"person","score":0.9,"box":[%f,0.4,0.1,0.3]},{"label":"dog","score":0.2,"box":[0.1,0.4,0.1,0.1]}]}`+"\n", *in.ID, 0.05+float64(n%40)*0.02)
		}
	}()
	return pictures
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
