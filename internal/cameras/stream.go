package cameras

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"time"

	"github.com/Kron00/jiris/internal/direct"
	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/record"
	"github.com/Kron00/jiris/internal/store"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

const (
	behind = 2 * time.Second  // a phone that is so late gets no more pictures until the next key frame
	ahead  = 3 * time.Second  // how much of a recording comes early
	again  = 15 * time.Second // how often a long answer looks if the phone may still watch
)

var errGone = errors.New("the phone may not watch any more")

// StreamLive sends live video in the format of docs/stream.md, from the last key frame on. The hub has
// that in memory, so the picture is there after one round trip. allowed says if the phone may still watch.
func (m *Manager) StreamLive(ctx context.Context, w *direct.Writer, id string, sub, sound bool, allowed func() bool) error {
	feed, err := m.Watch(ctx, id, sub)
	if err != nil {
		return err
	}
	defer feed.Close()
	type clock struct {
		at  time.Time
		pts int64
	}
	clocks, settings := map[int]clock{}, map[int]*media.Track{}
	began, skipping := time.Now(), false
	check := time.NewTicker(again)
	defer check.Stop()
	for {
		var f *media.Frame
		var ok bool
		select {
		case f, ok = <-feed.Frames:
		default: // nothing waits, so the phone gets what there is
			if err := w.Flush(); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-check.C:
				if !allowed() {
					return errGone
				}
				continue
			case f, ok = <-feed.Frames:
			}
		}
		if !ok {
			return nil
		}
		if !f.Track.Video && (!sound || f.Track.Codec == nil) {
			continue
		}
		if late := f.Time.After(began) && time.Since(f.Time) > behind; late || skipping {
			if skipping = late || !(f.Track.Video && f.Key); skipping {
				continue
			}
		}
		c, ok := clocks[f.Track.ID]
		if !ok {
			c = clock{f.Time, f.PTS}
			clocks[f.Track.ID] = c
		}
		// The clock of the camera is even. The moment when a picture arrives is not.
		at := c.at.Add(ticks(f.PTS-c.pts, f.Track.ClockRate))
		if off := f.Time.Sub(at); off.Abs() > time.Second { // the camera set its clock, or it runs differently
			at = f.Time
			clocks[f.Track.ID] = clock{f.Time, f.PTS}
		}
		if settings[f.Track.ID] != f.Track {
			if f.Track.Video && !f.Key {
				continue
			}
			known, err := w.Settings(at, f.Track.Codec)
			if err != nil {
				return err
			}
			if !known {
				continue
			}
			settings[f.Track.ID] = f.Track
		}
		if f.Track.Video {
			err = w.Units(key(f.Key), at, f.Units)
		} else {
			err = w.Put(direct.Sound, direct.Key, at, f.Units...)
		}
		if err != nil {
			return err
		}
	}
}

func key(yes bool) byte {
	if yes {
		return direct.Key
	}
	return 0
}

func ticks(n int64, rate int) time.Duration {
	return time.Duration(n/int64(rate))*time.Second + time.Duration(n%int64(rate))*time.Second/time.Duration(rate)
}

// Play is what somebody wants to see of the recordings.
type Play struct {
	From  time.Time
	Speed float64
	Still bool // only the key frame at or before From
	Sound bool
}

// onlyKeys is the speed above which only key frames come.
const onlyKeys = 4

// StreamRecording sends recordings in the format of docs/stream.md.
func (m *Manager) StreamRecording(ctx context.Context, w *direct.Writer, id string, p Play, allowed func() bool) error {
	start, err := m.next(ctx, id, p.From)
	if errors.Is(err, store.ErrNotFound) && time.Since(p.From) < 10*time.Second { // the newest part is not in the file yet
		p.From = p.From.Add(-5 * time.Second)
		start, err = m.next(ctx, id, p.From)
	}
	if err != nil {
		return err
	}
	out := &player{w: w, p: p, clock: maxTime(p.From, start), began: time.Now()}
	at, last, checked := out.clock, time.Now(), time.Now()
	var path string // of the last file, and how many of its parts went out
	var sent int
	for {
		list, err := m.Segments(ctx, id, at, at.Add(5*time.Minute))
		if err != nil {
			return err
		}
		more := false
		for _, seg := range list {
			from := 0
			if seg.Path == path {
				from = sent
			} else if path == "" {
				from = keyBefore(seg, p.From)
			}
			if from >= len(seg.Parts) {
				continue
			}
			file, err := m.File(ctx, seg)
			if err != nil {
				if out.w.Begun() {
					return err
				}
				return store.ErrNotFound
			}
			err = out.file(ctx, file, seg, from)
			file.Close()
			if err != nil || p.Still {
				return errors.Join(err, w.Flush())
			}
			path, sent, at, last, more = seg.Path, len(seg.Parts), seg.End, time.Now(), true
			if time.Since(checked) > again {
				if checked = time.Now(); !allowed() {
					return errGone
				}
			}
		}
		if more {
			continue
		}
		// This is where the camera records right now, or there is a gap.
		if start, err := m.next(ctx, id, at); err == nil && start.After(at) {
			at, last = start, time.Now()
			continue
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if time.Since(last) > again {
			return errors.Join(w.Put(direct.End, 0, at), w.Flush())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// next finds the start of the first recording that has something after a moment. It can begin before it.
func (m *Manager) next(ctx context.Context, id string, at time.Time) (time.Time, error) {
	start, err := m.Store.NextSegment(ctx, id, at)
	if err == nil || !errors.Is(err, store.ErrNotFound) {
		return start, err
	}
	open, err := m.Segments(ctx, id, at, time.Now().Add(time.Hour))
	if err != nil {
		return start, err
	}
	if len(open) == 0 {
		return start, store.ErrNotFound
	}
	return open[0].Start, nil
}

// keyBefore finds the part of a file with which a player starts to show a moment.
func keyBefore(seg record.Segment, at time.Time) (found int) {
	now := seg.Start
	for i, p := range seg.Parts {
		if now.After(at) {
			break
		}
		if p.Key {
			found = i
		}
		now = now.Add(p.Duration)
	}
	return found
}

// player sends files at the speed at which somebody watches them.
type player struct {
	w        *direct.Writer
	p        Play
	clock    time.Time // the time in the recording that plays at began
	began    time.Time
	end      time.Time // of what went out until now
	settings []codecs.Codec
}

type sample struct {
	track   *fmp4.InitTrack
	at      time.Time // when a decoder needs it
	show    time.Time
	key     bool
	payload []byte
}

func (o *player) file(ctx context.Context, file io.ReaderAt, seg record.Segment, from int) error {
	head := make([]byte, seg.InitSize)
	if _, err := file.ReadAt(head, 0); err != nil {
		return err
	}
	var init fmp4.Init
	if err := init.Unmarshal(bytes.NewReader(head)); err != nil {
		return err
	}
	tracks := map[int]*fmp4.InitTrack{}
	for _, t := range init.Tracks {
		if t.Codec.IsVideo() || o.p.Sound && o.p.Speed == 1 && !o.p.Still {
			tracks[t.ID] = t
		}
	}
	jump := byte(0)
	now := seg.Start
	for i, part := range seg.Parts {
		start := now
		now = now.Add(part.Duration)
		if i < from {
			continue
		}
		if o.p.Speed > onlyKeys && !part.Key {
			continue
		}
		if gap := start.Sub(o.end); !o.end.IsZero() && gap > 2*time.Second && i == from {
			jump, o.clock = direct.Jump, o.clock.Add(gap)
		}
		if err := o.wait(ctx, start); err != nil {
			return err
		}
		data := make([]byte, part.Size)
		if _, err := file.ReadAt(data, part.Offset); err != nil {
			return err
		}
		list, err := inOrder(data, seg.Start, tracks)
		if err != nil {
			return err
		}
		for _, s := range list {
			if o.p.Speed > onlyKeys && !s.key {
				continue
			}
			if err := o.put(s, jump); err != nil {
				return err
			}
			if s.track.Codec.IsVideo() {
				if jump = 0; o.p.Still {
					return nil
				}
			}
		}
		o.end = now
		if err := o.w.Flush(); err != nil {
			return err
		}
	}
	return nil
}

// wait holds back what the phone does not need yet.
func (o *player) wait(ctx context.Context, start time.Time) error {
	due := time.Duration(float64(start.Sub(o.clock)-ahead) / o.p.Speed)
	left := due - time.Since(o.began)
	if left <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(left):
		return nil
	}
}

func (o *player) put(s sample, jump byte) error {
	i := 0
	if !s.track.Codec.IsVideo() {
		i = 1
	}
	if o.settings == nil {
		o.settings = make([]codecs.Codec, 2)
	}
	if !same(o.settings[i], s.track.Codec) {
		known, err := o.w.Settings(s.show, s.track.Codec)
		if err != nil || !known {
			return err
		}
		o.settings[i] = s.track.Codec
	}
	if i == 1 {
		return o.w.Put(direct.Sound, direct.Key, s.show, s.payload)
	}
	return o.w.Put(direct.Picture, key(s.key)|jump, s.show, s.payload)
}

// inOrder reads one part of a file, in the order of decoding. Its pictures have the form of the stream already.
func inOrder(data []byte, start time.Time, tracks map[int]*fmp4.InitTrack) ([]sample, error) {
	var parts fmp4.Parts
	if err := parts.Unmarshal(data); err != nil {
		return nil, err
	}
	var list []sample
	for _, part := range parts {
		for _, t := range part.Tracks {
			track := tracks[t.ID]
			if track == nil {
				continue
			}
			at, rate := int64(t.BaseTime), int(track.TimeScale)
			for _, s := range t.Samples {
				list = append(list, sample{track, start.Add(ticks(at, rate)), start.Add(ticks(at+int64(s.PTSOffset), rate)), !s.IsNonSyncSample, s.Payload})
				at += int64(s.Duration)
			}
		}
	}
	slices.SortStableFunc(list, func(a, b sample) int { return a.at.Compare(b.at) })
	return list, nil
}

// same says if a decoder can go on with the settings that it has.
func same(a, b codecs.Codec) bool { return a != nil && reflect.DeepEqual(a, b) }
