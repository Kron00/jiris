// Package watch looks at small pictures of each camera and makes events: motion, and the people,
// cars and animals that the detector finds. It may fail or be slow. Recording does not depend on it.
package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/detect"
	"github.com/Kron00/jiris/internal/jail"
	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/safefile"
	"github.com/Kron00/jiris/internal/store"
	"github.com/Kron00/jiris/internal/strip"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

const (
	defaultSize = 320             // of the small pictures when no detector says what it wants
	linger      = 3 * time.Second // detection goes on this long after the last motion
	quiet       = 5 * time.Second // motion with a shorter pause is one motion
	burstWindow = 2 * time.Second // burst at higher FPS when motion starts so events confirm fast
)

// Watcher watches all cameras.
type Watcher struct {
	Store    *store.Store
	Cameras  *cameras.Manager
	Detector *detect.Client // may be nil
	Folder   string         // of the pictures of events
	Strips   *strip.Strips  // of the small pictures for scrubbing. May be nil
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
	if !c.Enabled || !c.Motion.Enabled && !c.Detect.Enabled && !w.strips(c) || w.ctx.Err() != nil {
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

// frame is the working YUV420p frame decoded from the camera. Keeping native aspect ratio
// up to 1280x720 avoids squishing distant people and lets us cut crisp motion-guided ROIs
// for any detector size without restarting ffmpeg when detectors fail over.
type frame struct {
	width, height int
	high          int // display height for this width (handles squeezed sub-streams)
}

// tidy keeps a box inside the picture.
func tidy(b [4]float64) ([4]float64, bool) {
	left, top, right, bottom := max(b[0], 0), max(b[1], 0), min(b[0]+b[2], 1), min(b[1]+b[3], 1)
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

func activeLatencyMS(s detect.Status) float64 {
	for _, d := range s.Detectors {
		if d.Kind == s.Active && d.State == "ready" && d.MS > 0 {
			return d.MS
		}
	}
	return 0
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
	width, height := workSize(from, high)
	displayH := height
	if s := w.Cameras.Status(c.ID); s.Width > 0 && s.Height > 0 {
		displayH = max(width*s.Height/s.Width/2*2, 2)
	}

	args := []string{"-n", "5", "ffmpeg", "-v", "error", "-nostdin"}
	var files jail.Files
	// Not for H.265: with a bad picture, a camera can write outside of the memory that ffmpeg has for the
	// graphics chip (CVE-2026-125202). It can come back when Ubuntu 26.04 has the fix, which is in ffmpeg
	// 7.1.6 and 9.1. Until then the processor reads H.265. Most cameras have H.264 for the small picture.
	if hardware && format != "hevc" {
		if _, err := os.Stat(graphics); err == nil {
			args, files.Graphics = append(args, "-hwaccel", "vaapi", "-hwaccel_device", graphics), graphics
		}
	}
	// Output full-range BT.601 YUV420p (1.5 bytes/px instead of 3): keeps native aspect ratio up to
	// 1280x720, feeds pure luma directly to motion detection, and matches JFIF/cropYUVToRGB colors.
	// On BT.709 HD streams the matrix conversion adds ~0.3 ms/frame vs unmatrixed scaling in exchange
	// for accurate colors matching RGB24.
	vf := fmt.Sprintf("scale=%d:%d:flags=area:out_color_matrix=bt601:out_range=pc,format=yuvj420p", width, height)
	args = append(args, "-threads", "1", "-flags", "low_delay", "-fflags", "nobuffer", "-probesize", "65536", "-analyzeduration", "0", "-use_wallclock_as_timestamps", "1",
		"-f", format, "-i", "pipe:0", "-an", "-fps_mode", "passthrough", "-vf", vf,
		"-f", "rawvideo", "pipe:1")
	if w.strips(c) {
		args = append(args, "-an", "-fps_mode", "passthrough", "-vf", w.small(c.ID, from, high), "-c:v", "mjpeg", "-q:v", "6", "-flush_packets", "1", "-f", "image2pipe", "pipe:3")
	}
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
	if w.strips(c) {
		read, write, err := os.Pipe()
		if err != nil {
			return 0, err
		}
		cmd.ExtraFiles = []*os.File{write} // it is file 3 there
		defer write.Close()
		go w.keepStrip(c.ID, read)
	}
	if err := jail.Start(cmd, files); err != nil {
		return 0, err
	}
	for _, file := range cmd.ExtraFiles {
		file.Close()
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
	l := newLook(w, c, frame{width, height, displayH})
	defer l.close()
	yuv := make([]byte, width*height*3/2)
	for {
		// A camera that hangs, or a decoder that never gives a picture.
		timer := time.AfterFunc(20*time.Second, cancel)
		_, err := io.ReadFull(out, yuv)
		timer.Stop()
		if err != nil {
			cancel()
			cmd.Wait()
			return pictures, errors.Join(err, errors.New(problem.String()))
		}
		pictures++
		l.pictureYUV(ctx, yuv, time.Now())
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

type detectJob struct {
	ctx   context.Context
	yuv   []byte
	blobs []motionBlob
	now   time.Time
}

// look is what is known about one camera while it is watched.
type look struct {
	w       *Watcher
	c       model.Camera
	f       frame
	motion  *motion
	tracker tracker
	every   time.Duration
	burst   time.Duration
	last    time.Time // when a picture was used last

	moving             bool
	movedFrom, movedTo time.Time
	lastWake           time.Time
	motionEvent        *model.Event

	// Single-slot latest-frame handoff to the detector worker: never builds a stale backlog,
	// and never drops a frame into an idle gap while the detector finishes its current call.
	slotMu  sync.Mutex
	running bool
	hasNext bool
	nextJob detectJob
	workBuf []byte // reusable YUV buffer owned by the active worker
	rgbBufs [3][]byte

	mutex   sync.Mutex // for the tracker and the events
	workers sync.WaitGroup
}

func newLook(w *Watcher, c model.Camera, f frame) *look {
	fps := max(min(c.Detect.FPS, 15), 2)
	burstFPS := 15.0
	l := &look{
		w:       w,
		c:       c,
		f:       f,
		motion:  newMotion(f.width, f.height, c.Motion),
		tracker: tracker{zones: c.Zones},
		every:   time.Duration(float64(time.Second) / fps),
		burst:   time.Duration(float64(time.Second) / burstFPS),
	}
	return l
}

func (l *look) samplingInterval(now time.Time) time.Duration {
	if (!l.moving && (l.motion.streak == 1 || now.Sub(l.lastWake) < 500*time.Millisecond)) ||
		(l.moving && now.Sub(l.movedFrom) < burstWindow) {
		return l.burst
	}
	l.mutex.Lock()
	candidate := l.tracker.hasCandidate(now)
	l.mutex.Unlock()
	if candidate {
		return l.burst
	}
	return l.every
}

func (l *look) pictureYUV(ctx context.Context, yuv []byte, now time.Time) {
	interval := l.samplingInterval(now)
	if now.Sub(l.last) < interval*9/10 {
		return
	}
	l.last = now
	var mr motionResult
	if l.c.Motion.Enabled {
		mr = l.motion.lookY(yuv[:l.f.width*l.f.height], l.f.width)
	} else {
		mr.moved, mr.wake = true, true
	}
	if mr.wake {
		l.lastWake = now
	}
	if mr.moved {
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
	following := slices.ContainsFunc(l.tracker.tracks, func(t *track) bool {
		return (t.event != nil && now.Sub(t.still) < 10*time.Second) || isCandidate(t, now)
	})
	l.mutex.Unlock()
	wantDetect := detector && (mr.wake || (l.moving && now.Sub(l.movedTo) < linger) || following)
	if wantDetect {
		l.submit(ctx, yuv, mr.blobs, now)
		return
	}
	l.slotMu.Lock()
	idle := !l.running
	l.slotMu.Unlock()
	if idle {
		l.found(nil, nil, now) // lets old tracks end
	}
}

func (l *look) submit(ctx context.Context, yuv []byte, blobs []motionBlob, now time.Time) {
	l.slotMu.Lock()
	if len(l.nextJob.yuv) != len(yuv) {
		l.nextJob.yuv = make([]byte, len(yuv))
	}
	copy(l.nextJob.yuv, yuv)
	l.nextJob.ctx = ctx
	l.nextJob.blobs = append(l.nextJob.blobs[:0], blobs...)
	l.nextJob.now = now
	l.hasNext = true
	if l.running {
		l.slotMu.Unlock()
		return
	}
	l.running = true
	l.slotMu.Unlock()
	l.workers.Go(l.drain)
}

func (l *look) drain() {
	var blobs []motionBlob
	for {
		l.slotMu.Lock()
		if !l.hasNext {
			l.running = false
			l.slotMu.Unlock()
			return
		}
		// Swap buffers with the pending slot so zero allocations happen after warmup.
		job := l.nextJob
		l.nextJob.yuv, l.workBuf = l.workBuf, job.yuv
		blobs = append(blobs[:0], job.blobs...)
		l.hasNext = false
		l.slotMu.Unlock()

		if job.ctx.Err() != nil {
			continue
		}
		boxes, ok := l.detectFrame(job.ctx, l.workBuf, blobs, job.now)
		if ok {
			l.found(boxes, l.workBuf, job.now)
		}
	}
}

func (l *look) detectFrame(ctx context.Context, yuv []byte, blobs []motionBlob, now time.Time) ([]detection, bool) {
	status := l.w.Detector.Status()
	if status.Active == "" || status.Width <= 0 || status.Height <= 0 {
		return nil, false
	}
	detW, detH := status.Width, status.Height
	ms := activeLatencyMS(status)
	fullRect := image.Rect(0, 0, l.f.width, l.f.height)
	rois := roiRects(blobs, l.f.width, l.f.height, detW, detH)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Small-input detectors (e.g. Coral 320/384, dfine-n-416) or fast GPUs (<=25ms): pipeline
	// full-frame + motion ROI crop(s) concurrently so distant people are caught on the very first frame.
	if len(rois) > 0 && (detW <= 416 || (ms > 0 && ms <= 25)) {
		maxROIs := 1
		if ms > 0 && ms <= 25 {
			maxROIs = min(len(rois), 2)
		}
		rois = rois[:maxROIs]
		l.rgbBufs[0] = cropYUVToRGB(yuv, l.f.width, l.f.height, fullRect, detW, detH, l.rgbBufs[0])
		for i, r := range rois {
			l.rgbBufs[i+1] = cropYUVToRGB(yuv, l.f.width, l.f.height, r, detW, detH, l.rgbBufs[i+1])
		}
		var wg sync.WaitGroup
		var fullBoxes []detect.Box
		var fullErr error
		roiOut := make([]roiDetections, len(rois))
		roiErrs := make([]error, len(rois))

		wg.Go(func() {
			fullBoxes, fullErr = l.w.Detector.Find(ctx, detW, detH, l.rgbBufs[0])
		})
		for i, r := range rois {
			idx, rect, buf := i, r, l.rgbBufs[i+1]
			wg.Go(func() {
				b, err := l.w.Detector.Find(ctx, detW, detH, buf)
				roiOut[idx] = roiDetections{roi: rect, boxes: b}
				roiErrs[idx] = err
			})
		}
		wg.Wait()
		anyOK := fullErr == nil
		validROIs := roiOut[:0]
		for i, rd := range roiOut {
			if roiErrs[i] == nil {
				anyOK = true
				validROIs = append(validROIs, rd)
			}
		}
		if !anyOK {
			return nil, false
		}
		return remapAndMerge(fullBoxes, validROIs, l.f.width, l.f.height), true
	}

	// Higher-resolution CPU detectors (e.g. dfine-n-640 at ~32ms): run full-frame first for lowest
	// latency on normal/medium subjects, then zoom into the top motion ROI only if full-frame
	// missed the moving region (or while tracking a small/distant object).
	l.rgbBufs[0] = cropYUVToRGB(yuv, l.f.width, l.f.height, fullRect, detW, detH, l.rgbBufs[0])
	fullBoxes, err := l.w.Detector.Find(ctx, detW, detH, l.rgbBufs[0])
	if err != nil {
		return nil, false
	}
	if len(rois) == 0 {
		return remapAndMerge(fullBoxes, nil, l.f.width, l.f.height), true
	}
	l.mutex.Lock()
	smallTrack := l.tracker.hasSmallTrack(now)
	l.mutex.Unlock()
	for _, r := range rois {
		if smallTrack || !roiCovered(fullBoxes, r, l.f.width, l.f.height, l.c.Detect.Labels, l.c.Detect.MinScore) {
			l.rgbBufs[1] = cropYUVToRGB(yuv, l.f.width, l.f.height, r, detW, detH, l.rgbBufs[1])
			cropBoxes, cerr := l.w.Detector.Find(ctx, detW, detH, l.rgbBufs[1])
			if cerr == nil {
				return remapAndMerge(fullBoxes, []roiDetections{{roi: r, boxes: cropBoxes}}, l.f.width, l.f.height), true
			}
			break
		}
	}
	return remapAndMerge(fullBoxes, nil, l.f.width, l.f.height), true
}

type pendingEmit struct {
	kind   string
	event  model.Event
	box    [4]float64
	bestAt time.Time
}

func (l *look) found(all []detection, yuv []byte, now time.Time) {
	dets := all[:0:0]
	for _, d := range all {
		box, ok := tidy(d.Box.Box)
		if !ok || d.Score < l.c.Detect.MinScore || !slices.Contains(l.c.Detect.Labels, d.Label) || l.masked(box) {
			continue
		}
		d.Box.Box = box
		dets = append(dets, d)
	}
	var toEmit []pendingEmit
	l.mutex.Lock()
	live, ended := l.tracker.addDetections(dets, now)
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
		toEmit = append(toEmit, pendingEmit{kind: kind, event: *t.event, box: t.box, bestAt: t.bestAt})
	}
	endedEmits := l.prepareEnded(ended)
	l.mutex.Unlock()

	// Emit outside l.mutex so thumbnail encoding and SQLite writes never stall frame ingestion.
	for _, item := range toEmit {
		if item.kind == "started" {
			if yuv != nil {
				l.w.keepPictureYUV(item.event.ID, yuv, l.f, item.box)
			}
			l.w.betterPicture(l.c, item.event, item.bestAt)
		}
		l.w.save(item.kind, item.event)
	}
	for _, item := range endedEmits {
		l.w.betterPicture(l.c, item.event, item.bestAt)
		l.w.save("ended", item.event)
	}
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
	t.event.Label, t.event.Score, t.event.Box = t.label(), float64(int(t.best.Score*1000))/1000, append([]float64(nil), t.best.Box[:]...)
	t.event.Zones = append([]string{}, t.zones...)
}

func (l *look) prepareEnded(tracks []*track) []pendingEmit {
	if len(tracks) == 0 {
		return nil
	}
	out := make([]pendingEmit, 0, len(tracks))
	for _, t := range tracks {
		at := t.last.UTC()
		l.fill(t)
		t.event.EndedAt = &at
		out = append(out, pendingEmit{kind: "ended", event: *t.event, bestAt: t.bestAt})
	}
	return out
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
	ended := l.prepareEnded(l.tracker.end(time.Now()))
	l.mutex.Unlock()
	for _, item := range ended {
		l.w.betterPicture(l.c, item.event, item.bestAt)
		l.w.save("ended", item.event)
	}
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

// keepPictureYUV encodes and atomically publishes the initial event thumbnail from the YUV420p
// frame without blocking Notify behind slow disk fsyncs; durability sync runs in the background
// (and betterPicture replaces it with a full recording snapshot shortly after).
func (w *Watcher) keepPictureYUV(id string, yuv []byte, f frame, box [4]float64) {
	data := encodeYUVThumbnail(yuv, f.width, f.height, f.high, box)
	if len(data) == 0 {
		return
	}
	dst := w.Picture(id)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		slog.Error("cannot save the picture of an event", "error", err)
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		slog.Error("cannot save the picture of an event", "error", err)
		return
	}
	// Flush durability asynchronously so push notifications never wait on NVR disk fsyncs.
	w.all.Go(func() {
		_ = safefile.Sync(dst)
		_ = safefile.Sync(filepath.Dir(dst))
	})
}

func (w *Watcher) write(id string, data []byte) {
	if err := safefile.Replace(w.Picture(id), data, 0o640); err != nil {
		slog.Error("cannot save the picture of an event", "error", err)
	}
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
		w.write(e.ID, withBox(data, w.fit(ctx, data, e.Label, e.Box)))
	})
}

// Forget deletes the picture of an event.
func (w *Watcher) Forget(id string) { os.Remove(w.Picture(id)) }
