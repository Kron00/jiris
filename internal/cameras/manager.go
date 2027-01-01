// Package cameras keeps every camera connected and recording.
package cameras

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Kron00/jiris/internal/archive"
	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/record"
	"github.com/Kron00/jiris/internal/store"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

// queueLength is how many frames can wait for a slow disk: about 20 seconds of one camera.
const queueLength = 1000

// Manager runs all cameras.
type Manager struct {
	Store  *store.Store
	Folder string // of all recordings
	// Archive is the NAS that gets old recordings. May be nil.
	Archive *archive.Archive
	// Segment is about how long one file is. Default: record.DefaultSegment.
	Segment time.Duration
	// Changed gets each new status. It must not block.
	Changed func(id string, s model.Status)
	// SubChanged runs when a camera's sub-stream dimensions change. It must not block.
	SubChanged func(id string)

	mutex   sync.Mutex
	running map[string]*camera
	disk    error // why recordings cannot be written, or nil
	trying  sync.Mutex
	health  error // what the last try to write said
	tried   time.Time
	ctx     context.Context

	hlsMutex sync.Mutex
	hls      map[string]*hlsStream
	once     sync.Once
	slots    chan struct{} // how many pictures are made at once
}

type camera struct {
	settings  model.Camera
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	main      *hub
	sub       *hub
	mutex     sync.Mutex
	status    model.Status
	subWidth  int
	subHeight int
	open      []record.Segment // the file that is recorded right now, after those that are not in the index yet
	subRuns   bool
	subUsed   time.Time
}

// Start repairs what a power cut left, then connects all cameras. They run until ctx ends.
func (m *Manager) Start(ctx context.Context) error {
	m.ctx, m.running = ctx, map[string]*camera{}
	if err := m.repair(ctx); err != nil {
		return err
	}
	list, err := store.List[model.Camera](ctx, m.Store, store.Cameras)
	if err != nil {
		return err
	}
	for _, c := range list {
		m.Apply(c)
	}
	return nil
}

// Wait returns when all cameras ended their files. Call it after ctx ended.
func (m *Manager) Wait() {
	m.mutex.Lock()
	list := make([]*camera, 0, len(m.running))
	for _, c := range m.running {
		list = append(list, c)
	}
	m.mutex.Unlock()
	for _, c := range list {
		<-c.done
	}
}

// Apply starts a camera, or restarts it when its connection or its recording changed.
func (m *Manager) Apply(settings model.Camera) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	old := m.running[settings.ID]
	if old != nil {
		if sameConnection(old.settings, settings) {
			return // settings of a running camera never change, so that nobody needs a lock to read them
		}
		old.cancel()
		<-old.done
	}
	ctx, cancel := context.WithCancel(m.ctx)
	c := &camera{settings: settings, ctx: ctx, cancel: cancel, done: make(chan struct{}), main: newHub(), sub: newHub()}
	c.status = model.Status{State: "connecting", Since: time.Now().UTC()}
	m.running[settings.ID] = c
	if !settings.Enabled {
		c.status.State = "disabled"
		close(c.done)
		return
	}
	go m.run(ctx, c, settings)
}

func sameConnection(a, b model.Camera) bool {
	return a.Enabled == b.Enabled && a.Username == b.Username && a.Password == b.Password && a.Main == b.Main &&
		a.Audio == b.Audio && (a.Record.Mode == "off") == (b.Record.Mode == "off") &&
		(a.Sub == nil) == (b.Sub == nil) && (a.Sub == nil || *a.Sub == *b.Sub)
}

// Remove stops a camera.
func (m *Manager) Remove(id string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if c := m.running[id]; c != nil {
		c.cancel()
		<-c.done
		delete(m.running, id)
	}
}

// Status says how a camera works now.
func (m *Manager) Status(id string) model.Status {
	m.mutex.Lock()
	c := m.running[id]
	m.mutex.Unlock()
	if c == nil {
		return model.Status{State: "disabled"}
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.status
}

// Dimensions returns the known main and sub video dimensions for a camera.
func (m *Manager) Dimensions(id string) (mainW, mainH, subW, subH int) {
	m.mutex.Lock()
	c := m.running[id]
	m.mutex.Unlock()
	if c == nil {
		return 0, 0, 0, 0
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.status.Width, c.status.Height, c.subWidth, c.subHeight
}

func (m *Manager) set(c *camera, change func(*model.Status)) {
	c.mutex.Lock()
	before := c.status
	change(&c.status)
	if c.status.State != before.State {
		c.status.Since = time.Now().UTC()
	}
	now := c.status
	c.mutex.Unlock()
	if m.Changed != nil && (now.State != before.State || now.Recording != before.Recording) {
		m.Changed(c.settings.ID, now)
	}
}

func (m *Manager) run(ctx context.Context, c *camera, settings model.Camera) {
	defer close(c.done)
	log := slog.With("camera", settings.ID)
	wait := time.Second
	for {
		started := time.Now()
		src := media.Source{URL: settings.Main.URL, Username: settings.Username, Password: settings.Password, UDP: settings.Main.Transport == "udp", Basic: settings.Main.BasicLogin}
		sink := &sink{m: m, c: c, record: settings.Record.Mode != "off", audio: settings.Audio, frames: make(chan any, queueLength), log: log}
		var writer sync.WaitGroup
		writer.Go(sink.write)
		err := src.Run(ctx, sink)
		c.main.stop()
		close(sink.frames)
		writer.Wait()
		if ctx.Err() != nil {
			return
		}
		problem := media.ProblemNoRoute
		var reason *media.SourceError
		if errors.As(err, &reason) {
			problem = reason.Code
		}
		if time.Since(started) > time.Minute {
			wait = time.Second // it worked for a while, so this is a new problem
		}
		log.Warn("the camera stopped", "problem", problem, "error", err, "next_try", wait)
		m.set(c, func(s *model.Status) { s.State, s.Recording, s.Problem = "offline", false, &problem })
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		limit := 30 * time.Second
		if problem == media.ProblemLogin {
			limit = 5 * time.Minute // many cameras lock out who tries a wrong password too often
		}
		wait = min(wait*2, limit)
	}
}

// sink takes frames from the network loop and writes them in a goroutine of its own, so that a
// slow disk cannot disturb the connection.
type sink struct {
	m             *Manager
	c             *camera
	record, audio bool
	frames        chan any
	log           *slog.Logger
	dropping      bool
	// for the status
	since         time.Time
	pictures, all int
}

func (s *sink) Start(tracks []*media.Track) {
	if !s.audio {
		tracks = onlyVideo(tracks)
	}
	s.frames <- media.Files(tracks)
	s.c.main.Start(tracks)
}

func onlyVideo(tracks []*media.Track) []*media.Track {
	video := tracks[:0:0]
	for _, t := range tracks {
		if t.Video {
			video = append(video, t)
		}
	}
	return video
}

func (s *sink) Frame(f *media.Frame) {
	if f.Track.Video {
		s.measure(f)
	} else if !s.audio {
		return
	}
	s.c.main.Frame(f)
	if !s.record || f.Track.Codec == nil {
		return
	}
	if s.dropping && !(f.Track.Video && f.Key) {
		return
	}
	select {
	case s.frames <- f:
		s.dropping = false
	default:
		if !s.dropping {
			s.log.Error("the disk is too slow, pictures are lost")
		}
		s.dropping = true
	}
}

func (s *sink) measure(f *media.Frame) {
	if s.since.IsZero() {
		s.since = f.Time
		codec, width, height := describe(f.Track.Codec)
		s.m.set(s.c, func(st *model.Status) {
			st.State, st.Problem, st.Codec, st.Width, st.Height = "online", nil, codec, width, height
		})
	}
	s.pictures++
	for _, unit := range f.Units {
		s.all += len(unit)
	}
	if long := f.Time.Sub(s.since).Seconds(); long >= 5 {
		fps, kbps := float64(s.pictures)/long, int(float64(s.all)*8/1000/long)
		s.m.set(s.c, func(st *model.Status) { st.FPS, st.Kbps = float64(int(fps*10+0.5))/10, kbps })
		s.since, s.pictures, s.all = f.Time, 0, 0
	}
}

func describe(codec codecs.Codec) (name string, width, height int) {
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
		return "h265", width, height
	}
	return "", 0, 0
}

func (s *sink) write() {
	id := s.c.settings.ID
	w := &record.Writer{Folder: s.m.Folder, CameraID: id, Segment: s.m.Segment, Done: func(seg record.Segment) {
		// Not the context of the camera: the last file counts too.
		if err := s.m.Store.AddSegment(context.Background(), id, seg); err != nil {
			s.log.Error("a recording is not in the index", "error", err)
		}
		s.c.closed(seg.Path)
	}, Progress: s.c.progress}
	broken := false
	for item := range s.frames {
		var err error
		switch v := item.(type) {
		case []*media.Track:
			err = w.Start(v)
		case *media.Frame:
			if broken && !v.Key {
				continue
			}
			err = w.Write(v)
			if err == nil {
				broken = false
				s.recording(true)
			}
		}
		if err != nil {
			if !broken {
				s.log.Error("cannot record", "error", err)
			}
			broken = true
			w.Close()
			s.m.setDisk(err)
			s.recording(false)
		} else if !broken {
			s.m.setDisk(nil)
		}
	}
	if err := w.Close(); err != nil {
		s.log.Error("cannot end the recording", "error", err)
	}
}

// progress notes what an open file has.
func (c *camera) progress(seg record.Segment) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if n := len(c.open); n > 0 && c.open[n-1].Path == seg.Path {
		c.open[n-1] = seg
	} else {
		c.open = append(c.open, seg)
	}
}

// closed takes a file away that is in the index now.
func (c *camera) closed(path string) {
	c.mutex.Lock()
	c.open = slices.DeleteFunc(c.open, func(s record.Segment) bool { return s.Path == path })
	c.mutex.Unlock()
}

// Segments reads the recordings of a camera, with the files that are not in the index yet.
func (m *Manager) Segments(ctx context.Context, id string, from, to time.Time) ([]record.Segment, error) {
	m.mutex.Lock()
	c := m.running[id]
	m.mutex.Unlock()
	var open []record.Segment
	if c != nil { // before the index: in between the file can move there, but never the other way
		c.mutex.Lock()
		open = slices.Clone(c.open)
		c.mutex.Unlock()
	}
	list, err := m.Store.Segments(ctx, id, from, to)
	if err != nil {
		return nil, err
	}
	for _, s := range open {
		if n := len(list); s.Start.Before(to) && s.End.After(from) && (n == 0 || list[n-1].Start.Before(s.Start)) {
			list = append(list, s)
		}
	}
	return list, nil
}

// HasRecording says if there is a picture of this moment.
func (m *Manager) HasRecording(ctx context.Context, id string, at time.Time) (bool, error) {
	if yes, err := m.Store.HasRecording(ctx, id, at); yes || err != nil {
		return yes, err
	}
	m.mutex.Lock()
	c := m.running[id]
	m.mutex.Unlock()
	if c == nil {
		return false, nil
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return len(c.open) > 0 && at.After(c.open[0].Start.Add(-time.Second)) || c.status.Recording && time.Since(at) < 10*time.Second, nil
}

// Recorded says when a camera has recordings.
func (m *Manager) Recorded(ctx context.Context, id string, from, to time.Time) ([]store.Range, error) {
	list, err := m.Store.Recorded(ctx, id, from, to)
	if err != nil {
		return nil, err
	}
	open, err := m.Segments(ctx, id, to.Add(-time.Millisecond), to)
	if err == nil && len(open) == 0 {
		open, err = m.Segments(ctx, id, time.Now().Add(-10*time.Second), time.Now().Add(time.Hour))
	}
	if err != nil {
		return nil, err
	}
	for _, seg := range open {
		if !seg.Start.Before(to) || !seg.End.After(from) {
			continue
		}
		if n := len(list); n > 0 && seg.Start.Sub(list[n-1].To) < 2*time.Second {
			if seg.End.After(list[n-1].To) {
				list[n-1].To = seg.End
			}
			continue
		}
		list = append(list, store.Range{From: seg.Start, To: seg.End})
	}
	return list, nil
}

func (s *sink) recording(yes bool) {
	s.c.mutex.Lock()
	same := s.c.status.Recording == yes
	s.c.mutex.Unlock()
	if !same {
		s.m.set(s.c, func(st *model.Status) { st.Recording = yes })
	}
}

func (m *Manager) setDisk(err error) {
	m.mutex.Lock()
	m.disk = err
	m.mutex.Unlock()
}

// Healthy says why recording cannot work on this PC, or nil. A camera that is offline is not a
// reason: the updater would undo a good update because somebody unplugged a camera.
func (m *Manager) Healthy() error {
	m.mutex.Lock()
	disk := m.disk
	m.mutex.Unlock()
	if disk != nil {
		return disk
	}
	m.trying.Lock() // not the mutex above: recording needs that one, and a bad disk can take long
	defer m.trying.Unlock()
	if time.Since(m.tried) < time.Second { // strangers can ask this, so it must not work the disk
		return m.health
	}
	file, err := os.CreateTemp(m.Folder, ".health-")
	if err == nil {
		err = errors.Join(file.Close(), os.Remove(file.Name()))
	}
	m.tried, m.health = time.Now(), err
	return err
}

// repair finds files that are not in the index, such as those that a power cut left open.
func (m *Manager) repair(ctx context.Context) error {
	return filepath.WalkDir(m.Folder, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".mp4") {
			return err
		}
		name, err := filepath.Rel(m.Folder, path)
		if err != nil {
			return err
		}
		cameraID, start, ok := record.ReadName(name)
		if !ok {
			return nil
		}
		known, archived, err := m.Store.HasSegment(ctx, name)
		if archived { // the power went off after the copy to the NAS
			return os.Remove(path)
		}
		if known || err != nil {
			return err
		}
		seg, err := record.Repair(m.Folder, name, start)
		if err != nil {
			slog.Warn("removed a recording that has no whole picture", "path", name, "error", err)
			return os.Remove(path)
		}
		slog.Info("repaired a recording", "path", name)
		return m.Store.AddSegment(ctx, cameraID, seg)
	})
}

// Clean deletes the oldest recordings: those older than their camera keeps, and then as many as
// the disk needs. used says how full the disk is, in percent. A NAS that does not answer must not
// stop the rest.
func (m *Manager) Clean(ctx context.Context, keepFreePercent int, defaultKeepDays *int, used func() (float64, error)) error {
	list, err := store.List[model.Camera](ctx, m.Store, store.Cameras)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range list {
		days := c.Record.KeepDays
		if days == nil {
			days = defaultKeepDays
		}
		if days != nil {
			for _, archived := range []bool{false, true} {
				errs = append(errs, m.tooOld(ctx, c.ID, time.Now().AddDate(0, 0, -*days), archived))
			}
		}
		errs = append(errs, m.cleanCamera(ctx, c))
	}
	return errors.Join(append(errs, m.makeRoom(ctx, keepFreePercent, used))...)
}

func (m *Manager) tooOld(ctx context.Context, cameraID string, before time.Time, archived bool) error {
	for {
		old, err := m.Store.OldestIn(ctx, archived, cameraID, before, 500)
		if err != nil || len(old) == 0 {
			return err
		}
		if err := m.delete(ctx, old); err != nil {
			return err
		}
	}
}

func (m *Manager) makeRoom(ctx context.Context, keepFreePercent int, used func() (float64, error)) error {
	for {
		percent, err := used()
		if err != nil || percent <= float64(100-keepFreePercent) {
			return err
		}
		old, err := m.Store.OldestIn(ctx, false, "", time.Time{}, 50)
		if err != nil || len(old) == 0 {
			return err
		}
		slog.Info("the disk is full, deleting the oldest recordings", "files", len(old), "used_percent", percent)
		if err := m.delete(ctx, old); err != nil {
			return err
		}
	}
}

// unsure is how long a file of a camera that keeps only events waits: an event is known a little later,
// and it can go on for a while.
const unsure = 5 * time.Minute

func (m *Manager) cleanCamera(ctx context.Context, c model.Camera) error {
	for c.Record.Mode == "events" {
		pre, post := time.Duration(c.Record.PreSeconds)*time.Second, time.Duration(c.Record.PostSeconds)*time.Second
		old, err := m.Store.Unneeded(ctx, c.ID, time.Now().Add(-unsure-post), pre, post, 500)
		if err != nil {
			return err
		}
		if err := m.delete(ctx, old); err != nil {
			return err
		}
		if len(old) < 500 {
			break
		}
	}
	if c.Record.MaxGB == nil {
		return nil
	}
	size, err := m.Store.CameraBytes(ctx, c.ID)
	for limit := int64(*c.Record.MaxGB) * 1_000_000_000; err == nil && size > limit; {
		var old []store.OldSegment
		if old, err = m.Store.Oldest(ctx, c.ID, time.Time{}, 20); err != nil || len(old) == 0 {
			break
		}
		for i, one := range old {
			if size -= one.Size; size <= limit {
				old = old[:i+1]
				break
			}
		}
		err = m.delete(ctx, old)
	}
	return err
}

func (m *Manager) delete(ctx context.Context, list []store.OldSegment) error {
	gone := list[:0:0]
	var failed error
	for _, old := range list {
		if failed = m.remove(ctx, old); failed != nil {
			break
		}
		gone = append(gone, old)
	}
	if len(gone) == 0 {
		return failed
	}
	return errors.Join(failed, m.Store.ForgetSegments(ctx, gone))
}

func (m *Manager) remove(ctx context.Context, old store.OldSegment) error {
	if old.Archived {
		return m.removeArchived(ctx, old.Path)
	}
	path := filepath.Join(m.Folder, old.Path)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	os.Remove(filepath.Dir(path)) // the hour, and then the day, when they are empty
	os.Remove(filepath.Dir(filepath.Dir(path)))
	return nil
}

// Size is how many bytes the disk of the recordings has.
func (m *Manager) Size() (int64, error) {
	var fs syscall.Statfs_t
	err := syscall.Statfs(m.Folder, &fs)
	return int64(fs.Blocks) * int64(fs.Bsize), err
}

// Used says how full the disk of the recordings is, in percent.
func (m *Manager) Used() (float64, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(m.Folder, &fs); err != nil {
		return 0, err
	}
	return 100 - float64(fs.Bavail)*100/float64(fs.Blocks), nil
}

// DeleteRecordings deletes all recordings of a camera.
func (m *Manager) DeleteRecordings(ctx context.Context, id string) error {
	for {
		list, err := m.Store.Oldest(ctx, id, time.Time{}, 500)
		if err != nil || len(list) == 0 {
			return err
		}
		if err := m.delete(ctx, list); err != nil {
			return err
		}
	}
}
