// Package watch looks at small pictures of each camera and makes events: motion, and the people,
// cars and animals that the detector finds. It may fail or be slow. Recording does not depend on it.
package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/detect"
	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

const (
	defaultSize = 320             // of the small pictures when no detector says what it wants
	linger      = 3 * time.Second // detection goes on this long after the last motion
	quiet       = 5 * time.Second // motion with a shorter pause is one motion
)

// Watcher watches all cameras.
type Watcher struct {
	Store    *store.Store
	Cameras  *cameras.Manager
	Detector *detect.Client // may be nil
	Folder   string         // of the pictures of events
	// Notify gets started, updated and ended. It must not block.
	Notify func(kind string, e model.Event)

	ctx     context.Context
	mutex   sync.Mutex
	running map[string]*watched
	all     sync.WaitGroup
}

type watched struct {
	settings string
	cancel   context.CancelFunc
	done     chan struct{}
}

// Start gets ready. Then call Apply for each camera.
func (w *Watcher) Start(ctx context.Context) error {
	w.ctx, w.running = ctx, map[string]*watched{}
	if err := os.MkdirAll(w.Folder, 0o750); err != nil {
		return err
	}
	return w.Store.EndEvents(ctx)
}

// Wait returns when all events are saved. Call it after ctx ended.
func (w *Watcher) Wait() { w.all.Wait() }

// Apply starts to watch a camera, or starts again when its settings changed.
func (w *Watcher) Apply(c model.Camera) {
	text, _ := json.Marshal(c)
	w.mutex.Lock()
	defer w.mutex.Unlock()
	if old := w.running[c.ID]; old != nil {
		if old.settings == string(text) {
			return
		}
		w.stop(c.ID)
	}
	if !c.Enabled || !c.Motion.Enabled && !c.Detect.Enabled || w.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(w.ctx)
	one := &watched{settings: string(text), cancel: cancel, done: make(chan struct{})}
	w.running[c.ID] = one
	w.all.Go(func() {
		defer close(one.done)
		w.run(ctx, c)
	})
}

func (w *Watcher) stop(id string) {
	if old := w.running[id]; old != nil {
		old.cancel()
		<-old.done
		delete(w.running, id)
	}
}

// Remove stops watching a camera.
func (w *Watcher) Remove(id string) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	w.stop(id)
}

func (w *Watcher) run(ctx context.Context, c model.Camera) {
	hardware := true
	for ctx.Err() == nil {
		started := time.Now()
		pictures, err := w.watch(ctx, c, hardware)
		if ctx.Err() != nil {
			return
		}
		if pictures == 0 && !errors.Is(err, cameras.ErrOffline) && hardware {
			hardware = false // this graphics chip cannot read this camera
			continue
		}
		slog.Debug("watching stopped", "camera", c.ID, "error", err)
		wait := 2 * time.Second
		if time.Since(started) < 10*time.Second {
			wait = 10 * time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

func dimensions(codec codecs.Codec) (format string, width, height int) {
	switch c := codec.(type) {
	case *codecs.H264:
		var sps h264.SPS
		if sps.Unmarshal(c.SPS) == nil {
			width, height = sps.Width(), sps.Height()
		}
		return "h264", width, height
	case *codecs.H265:
		var sps h265.SPS
		if sps.Unmarshal(c.SPS) == nil {
			width, height = sps.Width(), sps.Height()
		}
		return "hevc", width, height
	}
	return "", 0, 0
}

const graphics = "/dev/dri/renderD128"

// frame is where the picture of the camera is inside the square that the detector wants.
type frame struct{ width, height, x, y, w, h int }

func fit(width, height, w, h int) frame {
	f := frame{width: width, height: height, w: width, h: width * h / w}
	if f.h > height {
		f.w, f.h = height*w/h, height
	}
	f.w, f.h = max(f.w&^1, 2), max(f.h&^1, 2)
	f.x, f.y = (width-f.w)/2&^1, (height-f.h)/2&^1
	return f
}

// inCamera changes a box of the square into one of the camera's picture.
func (f frame) inCamera(b [4]float64) ([4]float64, bool) {
	left := (b[0]*float64(f.width) - float64(f.x)) / float64(f.w)
	top := (b[1]*float64(f.height) - float64(f.y)) / float64(f.h)
	right, bottom := left+b[2]*float64(f.width)/float64(f.w), top+b[3]*float64(f.height)/float64(f.h)
	left, top, right, bottom = max(left, 0), max(top, 0), min(right, 1), min(bottom, 1)
	return [4]float64{left, top, right - left, bottom - top}, right-left > 0.003 && bottom-top > 0.003
}

func (w *Watcher) size() (width, height int) {
	if w.Detector != nil {
		if s := w.Detector.Status(); s.Active != "" {
			return s.Width, s.Height
		}
	}
	return defaultSize, defaultSize
}

// watch reads one connection of a camera. It returns how many pictures it saw.
func (w *Watcher) watch(ctx context.Context, c model.Camera, hardware bool) (pictures int, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	feed, err := w.Cameras.Watch(ctx, c.ID, true)
	if err != nil {
		return 0, err
	}
	defer feed.Close()
	video := feed.Tracks[slices.IndexFunc(feed.Tracks, func(t *media.Track) bool { return t.Video })]
	format, from, high := dimensions(video.Codec)
	if from == 0 || high == 0 {
		return 0, errors.New("a stream without a size")
	}
	width, height := w.size()
	f := fit(width, height, from, high)

	args := []string{"-n", "5", "ffmpeg", "-v", "error", "-nostdin"}
	if hardware {
		if _, err := os.Stat(graphics); err == nil {
			args = append(args, "-hwaccel", "vaapi", "-hwaccel_device", graphics)
		}
	}
	args = append(args, "-threads", "1", "-flags", "low_delay", "-fflags", "nobuffer", "-probesize", "65536", "-analyzeduration", "0", "-f", format, "-i", "pipe:0",
		"-an", "-fps_mode", "passthrough", "-vf", "scale="+strconv.Itoa(f.w)+":"+strconv.Itoa(f.h)+":flags=area,pad="+strconv.Itoa(width)+":"+strconv.Itoa(height)+":"+strconv.Itoa(f.x)+":"+strconv.Itoa(f.y)+":black",
		"-pix_fmt", "rgb24", "-f", "rawvideo", "pipe:1")
	cmd := exec.CommandContext(ctx, "nice", args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	var problem bytes.Buffer
	cmd.Stderr = &limited{&problem}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	go func() { // the pictures go in
		defer in.Close()
		for picture := range feed.Frames {
			if picture.Track.Video {
				if picture.Track != video { // the camera changed its picture
					return
				}
				if _, err := in.Write(cameras.AnnexB(picture)); err != nil {
					return
				}
			}
		}
	}()
	l := newLook(w, c, f)
	defer l.close()
	rgb := make([]byte, width*height*3)
	for {
		// A camera that hangs, or a decoder that never gives a picture.
		timer := time.AfterFunc(20*time.Second, cancel)
		_, err := io.ReadFull(out, rgb)
		timer.Stop()
		if err != nil {
			cancel()
			cmd.Wait()
			return pictures, errors.Join(err, errors.New(problem.String()))
		}
		pictures++
		l.picture(ctx, rgb, time.Now())
		if a, b := w.size(); a != width || b != height { // another detector took over
			cancel()
			cmd.Wait()
			return pictures, nil
		}
	}
}

// limited keeps the start of what ffmpeg says.
type limited struct{ *bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := 2000 - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// look is what is known about one camera while it is watched.
type look struct {
	w       *Watcher
	c       model.Camera
	f       frame
	motion  *motion
	tracker tracker
	every   time.Duration
	last    time.Time // when a picture was used last

	moving             bool
	movedFrom, movedTo time.Time
	motionEvent        *model.Event

	busy    atomic.Bool // the detector has a picture of this camera
	mutex   sync.Mutex  // for the tracker and the events
	workers sync.WaitGroup
}

func newLook(w *Watcher, c model.Camera, f frame) *look {
	l := &look{w: w, c: c, f: f, motion: newMotion(f.w, f.h, c.Motion), tracker: tracker{zones: c.Zones}}
	l.every = time.Duration(float64(time.Second) / max(min(c.Detect.FPS, 15), 2))
	return l
}

func (l *look) picture(ctx context.Context, rgb []byte, now time.Time) {
	if now.Sub(l.last) < l.every*9/10 {
		return
	}
	l.last = now
	stride := l.f.width * 3
	moves := l.motion.look(rgb[l.f.y*stride+l.f.x*3:], stride) || !l.c.Motion.Enabled
	if moves {
		if !l.moving {
			l.moving, l.movedFrom = true, now
		}
		l.movedTo = now
	} else if l.moving && now.Sub(l.movedTo) > quiet {
		l.endMotion()
	}
	detector := l.c.Detect.Enabled && l.w.Detector != nil && l.w.Detector.Status().Active != ""
	if !detector {
		l.onlyMotion(now)
	} else if l.motionEvent != nil {
		l.endMotionEvent()
	}
	l.mutex.Lock()
	following := slices.ContainsFunc(l.tracker.tracks, func(t *track) bool { return t.event != nil && now.Sub(t.still) < 10*time.Second })
	l.mutex.Unlock()
	if detector && (l.moving && now.Sub(l.movedTo) < linger || following) {
		if !l.busy.CompareAndSwap(false, true) {
			return // the detector is slower than the camera
		}
		copy := bytes.Clone(rgb)
		l.workers.Go(func() {
			defer l.busy.Store(false)
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			boxes, err := l.w.Detector.Find(ctx, l.f.width, l.f.height, copy)
			if err == nil {
				l.found(boxes, copy, now)
			}
		})
		return
	}
	if !l.busy.Load() {
		l.found(nil, nil, now) // lets old tracks end
	}
}

func (l *look) found(all []detect.Box, rgb []byte, now time.Time) {
	boxes := all[:0:0]
	for _, b := range all {
		box, ok := l.f.inCamera(b.Box)
		if !ok || b.Score < l.c.Detect.MinScore || !slices.Contains(l.c.Detect.Labels, b.Label) || l.masked(box) {
			continue
		}
		b.Box = box
		boxes = append(boxes, b)
	}
	l.mutex.Lock()
	defer l.mutex.Unlock()
	live, ended := l.tracker.add(boxes, now)
	for _, t := range live {
		if t.last != now {
			continue
		}
		kind := "updated"
		if t.event == nil {
			t.event, kind = &model.Event{ID: store.NewID(), CameraID: l.c.ID, StartedAt: t.first.UTC(), HasRecording: l.c.Record.Mode != "off", Zones: []string{}}, "started"
		} else if len(t.zones) == len(t.event.Zones) && t.label() == t.event.Label && t.best.Score < t.event.Score+0.1 {
			continue // nothing that somebody wants to know
		}
		l.fill(t)
		if kind == "started" {
			l.w.keepPicture(t.event.ID, rgb, l.f)
			l.w.betterPicture(l.c, *t.event, t.bestAt)
		}
		l.w.save(kind, *t.event)
	}
	l.end(ended)
}

func (l *look) masked(box [4]float64) bool {
	for _, mask := range l.c.Motion.Masks {
		if inside(mask, model.Point{box[0] + box[2]/2, min(box[1]+box[3], 0.999)}) {
			return true
		}
	}
	return false
}

func (l *look) fill(t *track) {
	t.event.Label, t.event.Score, t.event.Box = t.label(), float64(int(t.best.Score*1000))/1000, t.best.Box[:]
	t.event.Zones = append([]string{}, t.zones...)
}

func (l *look) end(tracks []*track) {
	for _, t := range tracks {
		at := t.last.UTC()
		l.fill(t)
		t.event.EndedAt = &at
		l.w.betterPicture(l.c, *t.event, t.bestAt)
		l.w.save("ended", *t.event)
	}
}

// onlyMotion makes events for cameras without a detector.
func (l *look) onlyMotion(now time.Time) {
	if !l.c.Motion.Enabled {
		return
	}
	if l.motionEvent == nil && l.moving && now.Sub(l.movedFrom) >= time.Second && now.Sub(l.movedTo) < time.Second {
		l.motionEvent = &model.Event{ID: store.NewID(), CameraID: l.c.ID, Label: "motion", StartedAt: l.movedFrom.UTC(), Zones: []string{}, HasRecording: l.c.Record.Mode != "off"}
		l.w.betterPicture(l.c, *l.motionEvent, now)
		l.w.save("started", *l.motionEvent)
	}
}

func (l *look) endMotionEvent() {
	at := l.movedTo.UTC()
	l.motionEvent.EndedAt = &at
	l.w.save("ended", *l.motionEvent)
	l.motionEvent = nil
}

func (l *look) endMotion() {
	l.moving = false
	if l.motionEvent != nil {
		l.endMotionEvent()
	}
	if l.c.Motion.Enabled && l.movedTo.After(l.movedFrom) {
		if err := l.w.Store.AddMotion(context.Background(), l.c.ID, store.Range{From: l.movedFrom, To: l.movedTo}); err != nil {
			slog.Error("cannot save motion", "error", err)
		}
	}
}

func (l *look) close() {
	l.workers.Wait()
	if l.moving {
		l.endMotion()
	}
	l.mutex.Lock()
	defer l.mutex.Unlock()
	l.end(l.tracker.end(time.Now()))
}

func (w *Watcher) save(kind string, e model.Event) {
	if err := w.Store.SaveEvent(context.Background(), e); err != nil {
		slog.Error("cannot save an event", "error", err)
		return
	}
	if w.Notify != nil {
		w.Notify(kind, e)
	}
}

// Picture is where the picture of an event is.
func (w *Watcher) Picture(id string) string { return filepath.Join(w.Folder, filepath.Base(id)+".jpg") }

// keepPicture saves the small picture that the detector saw. It is there at once.
func (w *Watcher) keepPicture(id string, rgb []byte, f frame) {
	picture := image.NewRGBA(image.Rect(0, 0, f.w, f.h))
	for y := range f.h {
		row := rgb[((f.y+y)*f.width+f.x)*3:]
		for x := range f.w {
			at := picture.PixOffset(x, y)
			picture.Pix[at], picture.Pix[at+1], picture.Pix[at+2], picture.Pix[at+3] = row[x*3], row[x*3+1], row[x*3+2], 255
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, picture, &jpeg.Options{Quality: 85}); err == nil {
		w.write(id, out.Bytes())
	}
}

func (w *Watcher) write(id string, data []byte) {
	path := w.Picture(id)
	if err := os.WriteFile(path+".new", data, 0o640); err != nil {
		slog.Error("cannot save the picture of an event", "error", err)
		return
	}
	os.Rename(path+".new", path)
}

// betterPicture takes the sharp picture from the recording, as soon as it is on the disk.
func (w *Watcher) betterPicture(c model.Camera, e model.Event, at time.Time) {
	w.all.Go(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(w.ctx), 15*time.Second)
		defer cancel()
		select {
		case <-time.After(1500*time.Millisecond - time.Since(at)):
		case <-w.ctx.Done():
		}
		if c.Record.Mode == "off" {
			at = time.Time{} // now is close enough
			if e.EndedAt != nil {
				return
			}
		}
		data, err := w.Cameras.Snapshot(ctx, c.ID, 1920, at)
		if err != nil {
			slog.Debug("no sharp picture of an event", "event", e.ID, "error", err)
			return
		}
		if _, err := w.Store.Event(ctx, e.ID); err != nil {
			return // deleted meanwhile
		}
		w.write(e.ID, data)
	})
}

// Forget deletes the picture of an event.
func (w *Watcher) Forget(id string) { os.Remove(w.Picture(id)) }
