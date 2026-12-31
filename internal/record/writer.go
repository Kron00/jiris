// Package record writes the recordings of a camera and finds them again.
package record

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/safefile"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
)

const (
	// DefaultSegment is about how long one file is. It ends at the first key frame after that.
	DefaultSegment = time.Minute
	// PartLength is about how long one part is.
	PartLength = time.Second
	// SaveEvery is how often an open file goes to the disk. A power cut loses about this and one part.
	SaveEvery = 2 * time.Second
)

// Part is one piece of a file that a player can load by itself.
type Part struct {
	Offset, Size int64
	Duration     time.Duration
	Key          bool
}

// Segment is one file of recordings. It is a fragmented MP4: an init block of InitSize bytes,
// then the parts. Everything before a power cut stays playable.
type Segment struct {
	Path       string // below the folder of all recordings
	Start, End time.Time
	InitSize   int64
	Size       int64
	Parts      []Part
	Archived   bool // the file is on the NAS
}

// Writer writes the frames of one camera into files. It is not safe for several goroutines.
type Writer struct {
	Folder   string // the folder of all recordings
	CameraID string
	// Segment is about how long one file is. Default: DefaultSegment.
	Segment time.Duration
	// Done gets each file when it is complete and on the disk, one after the other. It runs in a goroutine
	// of its own, so the next file can be open already. Close waits for it.
	Done func(Segment)
	// Progress gets the open file after each part. What it names can be played.
	Progress func(Segment)

	tracks  []*media.Track
	file    *os.File
	seg     Segment
	pending map[int]*pendingTrack
	partAt  time.Duration // video time at the start of the open part
	partKey bool
	number  uint32
	base    map[int]int64 // the DTS of each track at the start of the file
	opened  time.Time     // when the first picture of the file came
	after   time.Time     // the end of the file before, when this one goes on without a break

	sync   func(*os.File) error // for tests. nil: the real one
	end    chan Segment         // ends save of the open file
	saved  chan struct{}        // closed when all files before the open one are done
	failed chan error           // the first failure of save that nobody saw yet
}

// late is how much later or earlier than expected a picture can come from a slow network.
const late = 2 * time.Second

type pendingTrack struct {
	track   *media.Track
	last    *media.Frame // waits for the next frame, which says how long it lasts
	samples []*fmp4.Sample
	start   int64
}

// Start says which tracks come. It ends the open file, because one file has fixed tracks.
func (w *Writer) Start(tracks []*media.Track) error {
	err := w.Close()
	w.tracks = append([]*media.Track(nil), tracks...)
	return err
}

// Write adds a frame. The first frame of a file is always a key frame.
func (w *Writer) Write(f *media.Frame) error {
	if f.Track.Video {
		changed := false
		for i, t := range w.tracks {
			if t.ID == f.Track.ID && t != f.Track { // new resolution or codec settings
				w.tracks[i], changed = f.Track, true
			}
		}
		if w.file != nil && f.Key && (changed || f.Time.Sub(w.seg.Start) >= w.length()) {
			if err := w.finish(f); err != nil {
				return err
			}
		}
		if w.file == nil {
			if !f.Key {
				return nil
			}
			if err := w.open(f); err != nil {
				return err
			}
		}
		at := scale(f.DTS-w.base[f.Track.ID], f.Track.ClockRate)
		if p := w.pending[f.Track.ID]; p.last != nil && (f.Key || at-w.partAt >= PartLength) {
			if err := w.flush(f); err != nil {
				return err
			}
			w.partAt, w.partKey = at, f.Key
		}
	}
	if w.file == nil {
		return nil
	}
	return w.add(f)
}

func (w *Writer) length() time.Duration {
	if w.Segment > 0 {
		return w.Segment
	}
	return DefaultSegment
}

func (w *Writer) add(f *media.Frame) error {
	p := w.pending[f.Track.ID]
	if p == nil {
		return nil
	}
	if _, ok := w.base[f.Track.ID]; !ok {
		// Audio starts a bit after the picture that opened the file.
		w.base[f.Track.ID] = f.DTS - int64(f.Time.Sub(w.opened).Seconds()*float64(f.Track.ClockRate))
	}
	if p.last != nil {
		if f.DTS <= p.last.DTS {
			return nil // a camera that sends the same time twice
		}
		if err := p.push(f.DTS - p.last.DTS); err != nil {
			return err
		}
	}
	if len(p.samples) == 0 {
		p.start = f.DTS
	}
	p.last = f
	return nil
}

// push turns the frame that waits into a sample.
func (p *pendingTrack) push(duration int64) error {
	if len(p.samples) == 0 {
		p.start = p.last.DTS
	}
	payload := p.last.Units[0]
	if p.track.Video {
		// H.264 and H.265 have the same form in a file: each unit after its length.
		var err error
		if payload, err = h264.AVCC(p.last.Units).Marshal(); err != nil {
			return err
		}
	}
	p.samples = append(p.samples, &fmp4.Sample{
		Duration: uint32(duration), PTSOffset: int32(p.last.PTS - p.last.DTS),
		IsNonSyncSample: !p.last.Key, Payload: payload,
	})
	p.last = nil
	return nil
}

func (w *Writer) open(f *media.Frame) error {
	start := f.Time.UTC()
	// The network delays pictures now and then. That must not look like a gap in the recording, so a file
	// starts where the one before ended. It takes over an eighth of the difference, because the clock of
	// a camera runs a bit faster or slower than ours.
	if off := start.Sub(w.after); off.Abs() < late {
		start = w.after.Add(off / 8)
	}
	w.after, w.opened = time.Time{}, f.Time
	name := Name(w.CameraID, start)
	path := filepath.Join(w.Folder, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	init := fmp4.Init{}
	w.pending, w.base = map[int]*pendingTrack{}, map[int]int64{f.Track.ID: f.DTS}
	for _, t := range w.tracks {
		init.Tracks = append(init.Tracks, &fmp4.InitTrack{ID: t.ID, TimeScale: uint32(t.ClockRate), Codec: t.Codec})
		w.pending[t.ID] = &pendingTrack{track: t}
	}
	if err := init.Marshal(file); err != nil {
		return errors.Join(err, file.Close(), os.Remove(path))
	}
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return errors.Join(err, file.Close(), os.Remove(path))
	}
	w.file, w.number, w.partAt, w.partKey = file, 0, 0, true
	w.seg = Segment{Path: name, Start: start, End: start, InitSize: size, Size: size}
	if w.failed == nil {
		w.failed = make(chan error, 1)
	}
	before := w.saved
	w.end, w.saved = make(chan Segment, 1), make(chan struct{})
	go w.save(file, w.end, before, w.saved)
	return nil
}

// save brings an open file to the disk again and again, and then ends it. It has a goroutine of its own,
// because a disk can take long for that, and recording must not wait.
func (w *Writer) save(file *os.File, end <-chan Segment, before <-chan struct{}, saved chan<- struct{}) {
	defer close(saved)
	sync := w.sync
	if sync == nil {
		sync = (*os.File).Sync
	}
	fail := func(err error) {
		if err != nil {
			select {
			case w.failed <- fmt.Errorf("cannot save the recording: %w", err):
			default:
			}
		}
	}
	named := false // the folders know the file, also after a power cut
	all := func() {
		err := sync(file)
		for folder := filepath.Dir(file.Name()); !named && err == nil; folder = filepath.Dir(folder) {
			err = safefile.Sync(folder)
			named = folder == filepath.Clean(w.Folder) || folder == filepath.Dir(folder)
		}
		fail(err)
	}
	clock := time.NewTicker(SaveEvery)
	defer clock.Stop()
	for {
		select {
		case <-clock.C:
			all()
		case seg := <-end:
			all()
			fail(file.Close())
			if before != nil {
				<-before
			}
			if len(seg.Parts) > 0 && w.Done != nil {
				w.Done(seg)
			}
			return
		}
	}
}

// flush writes the open part. next is the picture after it, or nil at the end.
func (w *Writer) flush(next *media.Frame) error {
	part := fmp4.Part{SequenceNumber: w.number}
	var length time.Duration
	for _, t := range w.tracks {
		p := w.pending[t.ID]
		if t.Video && p.last != nil {
			duration := int64(t.ClockRate / 25) // the last picture of a stream that ended
			if next != nil && next.DTS > p.last.DTS {
				duration = next.DTS - p.last.DTS
			}
			if err := p.push(duration); err != nil {
				return err
			}
		}
		if len(p.samples) == 0 {
			continue
		}
		base := p.start - w.base[t.ID]
		if base < 0 {
			base = 0
		}
		part.Tracks = append(part.Tracks, &fmp4.PartTrack{ID: t.ID, BaseTime: uint64(base), Samples: p.samples})
		if t.Video {
			var ticks int64
			for _, s := range p.samples {
				ticks += int64(s.Duration)
			}
			length = scale(ticks, t.ClockRate)
		}
		p.samples = nil
	}
	if len(part.Tracks) == 0 {
		return nil
	}
	select {
	case err := <-w.failed:
		return err
	default:
	}
	var buffer seekBuffer
	if err := part.Marshal(&buffer); err != nil {
		return err
	}
	// One write for a part, so a full disk or a power cut leaves at most one broken part.
	if _, err := w.file.WriteAt(buffer.data, w.seg.Size); err != nil {
		return fmt.Errorf("cannot write the recording: %w", err)
	}
	size := int64(len(buffer.data))
	w.seg.Parts = append(w.seg.Parts, Part{Offset: w.seg.Size, Size: size, Duration: length, Key: w.partKey})
	w.seg.Size += size
	w.seg.End = w.seg.End.Add(length)
	w.number++
	if w.Progress != nil {
		w.Progress(w.seg)
	}
	return nil
}

func (w *Writer) finish(next *media.Frame) error {
	if w.file == nil {
		return nil
	}
	err := w.flush(next)
	w.end <- w.seg // save closes it
	w.file = nil
	if next != nil {
		w.after = w.seg.End
	}
	return err
}

// Close ends the open file, and waits until all files are on the disk.
func (w *Writer) Close() error {
	err := w.finish(nil)
	if w.saved != nil {
		<-w.saved
	}
	select {
	case failed := <-w.failed:
		err = errors.Join(err, failed)
	default:
	}
	return err
}

// The names of files are camera/day/hour/minute-second, in UTC. Without .mp4: Go would read its 4 as the minute.
const names = "2006-01-02/15/04-05.000"

// Name is where the file of a camera that starts at this time is, below the folder of all recordings.
func Name(cameraID string, start time.Time) string {
	return filepath.Join(cameraID, filepath.FromSlash(start.UTC().Format(names))+".mp4")
}

// ReadName is the other way. ok says if it is the name of a recording.
func ReadName(name string) (cameraID string, start time.Time, ok bool) {
	cameraID, at, _ := strings.Cut(filepath.ToSlash(name), "/")
	at, ok = strings.CutSuffix(at, ".mp4")
	start, err := time.Parse(names, at)
	return cameraID, start, ok && err == nil && cameraID != ""
}

func scale(ticks int64, rate int) time.Duration {
	return time.Duration(ticks/int64(rate))*time.Second + time.Duration(ticks%int64(rate))*time.Second/time.Duration(rate)
}

// Repair reads a file that a power cut left open, and cuts off a part that is not whole.
func Repair(folder, name string, start time.Time) (Segment, error) {
	seg := Segment{Path: name, Start: start.UTC(), End: start.UTC()}
	file, err := os.OpenFile(filepath.Join(folder, name), os.O_RDWR, 0)
	if err != nil {
		return seg, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return seg, err
	}
	var header [8]byte
	var offset, partStart int64
	for offset+8 <= info.Size() {
		if _, err := file.ReadAt(header[:], offset); err != nil {
			return seg, err
		}
		size, kind := int64(binary.BigEndian.Uint32(header[:4])), string(header[4:])
		if size < 8 || offset+size > info.Size() {
			break
		}
		switch kind {
		case "ftyp", "moov":
			seg.InitSize = offset + size
		case "moof":
			partStart = offset
		case "mdat":
			data := make([]byte, offset+size-partStart)
			if _, err := file.ReadAt(data, partStart); err != nil {
				return seg, err
			}
			part, err := readPart(file, seg.InitSize, data)
			if err != nil {
				return seg, err
			}
			part.Offset, part.Size = partStart, int64(len(data))
			seg.Parts = append(seg.Parts, part)
			seg.End = seg.End.Add(part.Duration)
			seg.Size = offset + size
		}
		offset += size
	}
	if len(seg.Parts) == 0 {
		return seg, errors.New("the file has no whole part")
	}
	return seg, file.Truncate(seg.Size)
}

func readPart(file io.ReaderAt, initSize int64, data []byte) (Part, error) {
	var init fmp4.Init
	if err := init.Unmarshal(io.NewSectionReader(file, 0, initSize)); err != nil {
		return Part{}, err
	}
	var parts fmp4.Parts
	if err := parts.Unmarshal(data); err != nil {
		return Part{}, err
	}
	for _, track := range init.Tracks {
		if !track.Codec.IsVideo() {
			continue
		}
		for _, part := range parts {
			for _, t := range part.Tracks {
				if t.ID == track.ID && len(t.Samples) > 0 {
					var ticks int64
					for _, s := range t.Samples {
						ticks += int64(s.Duration)
					}
					return Part{Duration: scale(ticks, int(track.TimeScale)), Key: !t.Samples[0].IsNonSyncSample}, nil
				}
			}
		}
	}
	return Part{}, nil
}

// seekBuffer is the io.WriteSeeker in memory that the MP4 library needs.
type seekBuffer struct {
	data []byte
	at   int
}

func (b *seekBuffer) Write(p []byte) (int, error) {
	if need := b.at + len(p); need > len(b.data) {
		b.data = append(b.data, make([]byte, need-len(b.data))...)
	}
	copy(b.data[b.at:], p)
	b.at += len(p)
	return len(p), nil
}

func (b *seekBuffer) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += int64(b.at)
	case io.SeekEnd:
		offset += int64(len(b.data))
	}
	if offset < 0 {
		return 0, errors.New("before the start")
	}
	b.at = int(offset)
	return offset, nil
}
