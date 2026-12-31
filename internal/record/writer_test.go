package record

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/testcam"
)

type toWriter struct {
	t *testing.T
	w *Writer
}

func (r toWriter) Start(tracks []*media.Track) {
	if err := r.w.Start(media.Files(tracks)); err != nil {
		r.t.Error(err)
	}
}
func (r toWriter) Frame(f *media.Frame) {
	if f.Track.Codec == nil {
		return
	}
	if err := r.w.Write(f); err != nil {
		r.t.Error(err)
	}
}

type keep struct{ frames *[]*media.Frame }

func (keep) Start([]*media.Track) {}
func (k keep) Frame(f *media.Frame) {
	if f.Track.Video && (f.Key || len(*k.frames) > 0) {
		*k.frames = append(*k.frames, f)
	}
}

// framesOf reads pictures from a camera. The first one is a key frame.
func framesOf(t *testing.T, cam *testcam.Camera, long time.Duration) []*media.Frame {
	t.Helper()
	var frames []*media.Frame
	ctx, cancel := context.WithTimeout(t.Context(), long)
	defer cancel()
	(&media.Source{URL: cam.URL, Username: testcam.Username, Password: testcam.Password}).Run(ctx, keep{&frames})
	if len(frames) < 10 {
		t.Fatal("only", len(frames), "pictures")
	}
	return frames
}

// recordFor records a test camera and returns the files.
func recordFor(t *testing.T, cam *testcam.Camera, folder string, long time.Duration, end bool) []Segment {
	t.Helper()
	var done []Segment
	var mutex sync.Mutex // Done comes from another goroutine
	w := &Writer{Folder: folder, CameraID: "cam1", Segment: 3 * time.Second, Done: func(s Segment) {
		mutex.Lock()
		defer mutex.Unlock()
		done = append(done, s)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), long)
	defer cancel()
	src := media.Source{URL: cam.URL, Username: testcam.Username, Password: testcam.Password}
	if err := src.Run(ctx, toWriter{t, w}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the camera stopped: %v", err)
	}
	if end {
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	mutex.Lock()
	defer mutex.Unlock()
	return done
}

type probe struct {
	Streams []struct {
		CodecName string `json:"codec_name"`
		Frames    string `json:"nb_read_frames"`
	}
	Format struct{ Duration string }
}

// check decodes the whole file. ffmpeg must not find any error in it.
func check(t *testing.T, path string) (codecs map[string]int, seconds float64) {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-count_frames", "-show_entries",
		"stream=codec_name,nb_read_frames:format=duration", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	var p probe
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	codecs = map[string]int{}
	for _, s := range p.Streams {
		codecs[s.CodecName], _ = strconv.Atoi(s.Frames)
	}
	seconds, _ = strconv.ParseFloat(p.Format.Duration, 64)
	if text, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-f", "null", "-").CombinedOutput(); err != nil || len(text) > 0 {
		t.Errorf("%s has errors: %v %s", filepath.Base(path), err, text)
	}
	return codecs, seconds
}

func TestRecordsWithoutGaps(t *testing.T) {
	for name, c := range map[string]struct {
		encoder, codec, audio string
	}{"h264 with sound": {"libx264", "h264", "aac"}, "h265": {"libx265", "hevc", ""}, "h265 with G.711": {"libx265", "hevc", "pcm_mulaw"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			folder := t.TempDir()
			segments := recordFor(t, testcam.StartWith(t, c.encoder, c.audio, "testsrc2=size=640x360:rate=10"), folder, 11*time.Second, true)
			if len(segments) < 3 {
				t.Fatalf("%d files", len(segments))
			}
			for i, s := range segments {
				codecs, seconds := check(t, filepath.Join(folder, s.Path))
				length := s.End.Sub(s.Start).Seconds()
				// 10 pictures a second, and no picture is lost between two files.
				if want := int(length*10 + 0.5); codecs[c.codec] < want-1 || codecs[c.codec] > want+1 {
					t.Errorf("file %d: %d pictures in %.1f s", i, codecs[c.codec], length)
				}
				if c.audio != "" && codecs["aac"] < int(length*15*0.7) {
					t.Errorf("file %d: only %d pieces of sound in %.1f s", i, codecs["aac"], length)
				}
				if seconds < length-0.3 || seconds > length+0.3 {
					t.Errorf("file %d: %.2f s, but the index says %.2f s", i, seconds, length)
				}
				if !s.Parts[0].Key {
					t.Errorf("file %d does not start with a key frame", i)
				}
				if i > 0 {
					if gap := s.Start.Sub(segments[i-1].End).Abs(); gap > 100*time.Millisecond {
						t.Errorf("%v between file %d and %d", gap, i-1, i)
					}
				}
			}
		})
	}
}

// The clock of the camera is right, but the network delays pictures by up to a second.
func TestALateNetworkMakesNoGaps(t *testing.T) {
	t.Parallel()
	cam := testcam.StartWith(t, "libx264", "", "testsrc2=size=320x180:rate=10")
	frames := framesOf(t, cam, 3*time.Second)
	var segments []Segment
	w := &Writer{Folder: t.TempDir(), CameraID: "cam1", Segment: time.Second, Done: func(s Segment) { segments = append(segments, s) }}
	if err := w.Start([]*media.Track{frames[0].Track}); err != nil {
		t.Fatal(err)
	}
	begin, last := time.Now().Add(-time.Hour), int64(0)
	for round := range 20 {
		for i, f := range frames {
			g := *f
			g.PTS, g.DTS = f.PTS-frames[0].DTS+last, f.DTS-frames[0].DTS+last
			g.Time = begin.Add(scale(g.DTS, f.Track.ClockRate))
			if i%10 == 0 && round%2 == 1 {
				g.Time = g.Time.Add(900 * time.Millisecond)
			}
			if err := w.Write(&g); err != nil {
				t.Fatal(err)
			}
		}
		last += frames[len(frames)-1].DTS - frames[0].DTS + int64(frames[0].Track.ClockRate/10)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if len(segments) < 15 {
		t.Fatal(len(segments), "files")
	}
	for i := 1; i < len(segments); i++ {
		if gap := segments[i].Start.Sub(segments[i-1].End).Abs(); gap > 150*time.Millisecond {
			t.Errorf("%v between file %d and %d", gap, i-1, i)
		}
	}
	real := begin.Add(scale(last, frames[0].Track.ClockRate))
	if off := segments[len(segments)-1].End.Sub(real).Abs(); off > time.Second {
		t.Errorf("the index is %v off", off)
	}
}

func TestAPowerCutLosesAtMostOnePart(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	recordFor(t, testcam.Start(t, "libx264", true), folder, 5*time.Second, false)
	files, _ := filepath.Glob(filepath.Join(folder, "cam1/*/*/*.mp4"))
	if len(files) == 0 {
		t.Fatal("no files")
	}
	last := files[len(files)-1]
	// The disk got only half of the last part.
	file, err := os.OpenFile(last, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	file.Write([]byte{0, 0, 9, 0, 'm', 'o', 'o', 'f', 1, 2, 3})
	file.Close()
	name, _ := filepath.Rel(folder, last)
	start := time.Now()
	seg, err := Repair(folder, name, start)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(last)
	_, seconds := check(t, last)
	if info.Size() != seg.Size || !seg.Parts[0].Key || seconds < seg.End.Sub(start).Seconds()-0.3 {
		t.Errorf("%d bytes on disk, %d in the index, %.2f s, %+v", info.Size(), seg.Size, seconds, seg)
	}
}

// play writes a video of 10 pictures a second, in real time, and says how long the longest write took.
func play(t *testing.T, w *Writer, long time.Duration) (slowest time.Duration, problems []error) {
	t.Helper()
	frames := framesOf(t, testcam.StartWith(t, "libx264", "", "testsrc2=size=320x180:rate=10"), 3*time.Second)
	if err := w.Start([]*media.Track{frames[0].Track}); err != nil {
		t.Fatal(err)
	}
	period := frames[len(frames)-1].DTS - frames[0].DTS + int64(frames[0].Track.ClockRate/10)
	begin := time.Now()
	for i := 0; ; i++ {
		g := *frames[i%len(frames)]
		shift := int64(i/len(frames))*period - frames[0].DTS
		g.PTS, g.DTS = g.PTS+shift, g.DTS+shift
		at := scale(g.DTS, g.Track.ClockRate)
		if at >= long {
			return slowest, problems
		}
		g.Time = begin.Add(at)
		time.Sleep(time.Until(g.Time))
		started := time.Now()
		if err := w.Write(&g); err != nil {
			problems = append(problems, err)
			w.Close() // like the recorder, which goes on with the next key frame
		}
		slowest = max(slowest, time.Since(started))
	}
}

// Linux keeps what is written in memory for half a minute. So an open file has to be saved again and again,
// and the index must not name a file that is not on the disk.
func TestSavesOpenFiles(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	var mutex sync.Mutex
	saved := map[string][]time.Time{}
	size := map[string]int64{}
	var done []Segment
	w := &Writer{Folder: folder, CameraID: "cam1", Segment: 5 * time.Second}
	w.sync = func(file *os.File) error {
		info, err := file.Stat()
		if err != nil {
			return err
		}
		time.Sleep(1500 * time.Millisecond) // a very slow disk
		mutex.Lock()
		defer mutex.Unlock()
		name, _ := filepath.Rel(folder, file.Name())
		saved[name], size[name] = append(saved[name], time.Now()), info.Size()
		return file.Sync()
	}
	w.Done = func(s Segment) {
		mutex.Lock()
		defer mutex.Unlock()
		if size[s.Path] != s.Size {
			t.Errorf("%s: %d of %d bytes were on the disk when it came into the index", s.Path, size[s.Path], s.Size)
		}
		done = append(done, s)
	}
	slowest, problems := play(t, w, 16*time.Second)
	if err := w.Close(); err != nil || len(problems) > 0 {
		t.Fatal(err, problems)
	}
	if slowest > 500*time.Millisecond {
		t.Errorf("a slow disk held up the recording for %v", slowest)
	}
	if len(done) < 3 {
		t.Fatal(len(done), "files")
	}
	for i, s := range done {
		if i > 0 && s.Start.Before(done[i-1].Start) {
			t.Error("the files came in a wrong order")
		}
		for j := 1; j < len(saved[s.Path]); j++ {
			if gap := saved[s.Path][j].Sub(saved[s.Path][j-1]); gap > SaveEvery+1600*time.Millisecond {
				t.Errorf("%s was not saved for %v", s.Path, gap)
			}
		}
	}
	if len(saved[done[0].Path]) < 3 {
		t.Errorf("a file of 5 s was saved %d times", len(saved[done[0].Path]))
	}
}

func TestNames(t *testing.T) {
	t.Parallel()
	for start := time.Date(2026, 3, 9, 23, 0, 7, 596e6, time.UTC); start.Hour() != 1; start = start.Add(61 * time.Second) {
		name := Name("door", start)
		if id, at, ok := ReadName(name); !ok || id != "door" || !at.Equal(start) {
			t.Fatalf("%s is %s %v and not %v", name, id, at, start)
		}
	}
	for _, name := range []string{"", "a.mp4", ".health-1", "door/2026-03-09/23/00-07.596.mp4.part", "door/2026-03-09/23/x.mp4", "/2026-03-09/23/00-07.596.mp4"} {
		if _, _, ok := ReadName(name); ok {
			t.Errorf("%q is no recording", name)
		}
	}
}

func TestSaysThatTheDiskIsBroken(t *testing.T) {
	t.Parallel()
	broken := errors.New("input/output error")
	var tries atomic.Int32
	var files atomic.Int32
	w := &Writer{Folder: t.TempDir(), CameraID: "cam1", Segment: 4 * time.Second, Done: func(Segment) { files.Add(1) }}
	w.sync = func(file *os.File) error {
		if tries.Add(1) == 1 {
			return broken
		}
		return file.Sync()
	}
	_, problems := play(t, w, 9*time.Second)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || !errors.Is(problems[0], broken) {
		t.Fatalf("one failure has to come out once: %v", problems)
	}
	if files.Load() < 2 {
		t.Errorf("%d files: it has to go on when the disk works again", files.Load())
	}
}

func TestSaysWhyACameraDoesNotWork(t *testing.T) {
	t.Parallel()
	cam := testcam.Start(t, "libx264", false)
	for name, c := range map[string]struct {
		src  media.Source
		code string
	}{
		"wrong password": {media.Source{URL: cam.URL, Username: testcam.Username, Password: "wrong"}, media.ProblemLogin},
		"no login":       {media.Source{URL: cam.URL}, media.ProblemLogin},
		"nobody there":   {media.Source{URL: "rtsp://127.0.0.1:1/live"}, media.ProblemNoRoute},
		"no address":     {media.Source{URL: "http://127.0.0.1/"}, media.ProblemBadStream},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		err := c.src.Run(ctx, toWriter{t, &Writer{Folder: t.TempDir()}})
		cancel()
		var problem *media.SourceError
		if !errors.As(err, &problem) || problem.Code != c.code {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Another device can take the address of a camera and ask for the password in readable form.
func TestThePasswordOfACameraIsNotReadable(t *testing.T) {
	t.Parallel()
	cam := testcam.Start(t, "libx264", false)
	src := media.Source{URL: cam.URL, Username: testcam.Username, Password: testcam.Password}
	look := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		return src.Run(ctx, toWriter{t, &Writer{Folder: t.TempDir()}})
	}
	if err := look(); !errors.Is(err, context.DeadlineExceeded) || cam.Heard.Load() {
		t.Fatal("a normal camera", err, cam.Heard.Load())
	}
	cam.Basic.Store(true)
	var problem *media.SourceError
	if err := look(); !errors.As(err, &problem) || problem.Code != media.ProblemLogin || !strings.Contains(err.Error(), "basic_login") || cam.Heard.Load() {
		t.Fatal("it sent the password", err, cam.Heard.Load())
	}
	src.Basic = true
	if err := look(); !errors.Is(err, context.DeadlineExceeded) || !cam.Heard.Load() {
		t.Fatal("an old camera that the owner allowed", err)
	}
}
