// Package export makes MP4 files of recordings that people keep or send.
package export

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/jail"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/record"
	"github.com/Kron00/jiris/internal/safefile"
	"github.com/Kron00/jiris/internal/store"
)

// most is how many exports can wait, and share the part of the disk that all exports get. When the disk
// is full the oldest recordings go, so without a limit somebody could push out all of them.
const most, share = 20, 5

var (
	// ErrBusy says that enough exports wait already.
	ErrBusy = errors.New("too many exports wait")
	// ErrFull says that there is no room for one more.
	ErrFull = errors.New("the exports need too much space")
)

// Exports makes one file after the other, so that recording has the disk.
type Exports struct {
	Store   *store.Store
	Cameras *cameras.Manager
	Folder  string

	adding sync.Mutex
	mutex  sync.Mutex
	wake   chan struct{}
	stop   map[string]context.CancelFunc
	status map[string]float64 // progress of what runs
}

// Init makes the folder.
func (x *Exports) Init() error {
	x.wake, x.stop, x.status = make(chan struct{}, 1), map[string]context.CancelFunc{}, map[string]float64{}
	return os.MkdirAll(x.Folder, 0o750)
}

// Run works until ctx ends. What a restart interrupted starts again.
func (x *Exports) Run(ctx context.Context) {
	for ctx.Err() == nil {
		list, err := x.Store.Exports(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("cannot read the exports", "error", err)
		}
		var next *model.Export
		for i := range list { // newest first, so the last one that works is the oldest
			if list[i].State == "working" {
				next = &list[i]
			}
		}
		if next == nil {
			select {
			case <-ctx.Done():
			case <-x.wake:
			}
			continue
		}
		x.one(ctx, *next)
	}
}

// Add starts an export. Until it is ready, Bytes is about what it will need.
func (x *Exports) Add(ctx context.Context, e *model.Export) error {
	x.adding.Lock()
	defer x.adding.Unlock()
	segments, err := x.Cameras.Segments(ctx, e.CameraID, e.From, e.To)
	if err != nil {
		return err
	}
	for _, s := range segments {
		e.Bytes += s.Size / int64(max(e.Timelapse, 1))
	}
	size, err := x.Cameras.Size()
	if err != nil {
		return err
	}
	list, err := x.Store.Exports(ctx)
	if err != nil {
		return err
	}
	waiting, all := 0, e.Bytes
	for _, other := range list {
		all += other.Bytes
		if other.State == "working" {
			waiting++
		}
	}
	if waiting >= most {
		return ErrBusy
	}
	if all > size/share {
		return ErrFull
	}
	if err := x.Store.SaveExport(ctx, *e); err != nil {
		return err
	}
	select {
	case x.wake <- struct{}{}:
	default:
	}
	return nil
}

// Path is where the file of an export is.
func (x *Exports) Path(id string) string { return filepath.Join(x.Folder, filepath.Base(id)+".mp4") }

// Progress adds how far an export is.
func (x *Exports) Progress(e *model.Export) {
	x.mutex.Lock()
	defer x.mutex.Unlock()
	if e.State == "working" {
		e.Progress = x.status[e.ID]
	}
}

// Delete stops an export and deletes its file.
func (x *Exports) Delete(ctx context.Context, id string) error {
	if err := x.Store.DeleteExport(ctx, id); err != nil {
		return err
	}
	x.mutex.Lock()
	if stop := x.stop[id]; stop != nil {
		stop()
	}
	x.mutex.Unlock()
	if err := os.Remove(x.Path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (x *Exports) one(ctx context.Context, e model.Export) {
	work, cancel := context.WithCancel(ctx)
	x.mutex.Lock()
	x.stop[e.ID] = cancel
	x.mutex.Unlock()
	defer func() {
		cancel()
		x.mutex.Lock()
		delete(x.stop, e.ID)
		delete(x.status, e.ID)
		x.mutex.Unlock()
	}()
	err := x.make(work, e)
	if ctx.Err() != nil {
		return // after the restart
	}
	if _, gone := x.Store.Export(ctx, e.ID); errors.Is(gone, store.ErrNotFound) {
		os.Remove(x.Path(e.ID))
		return
	}
	e.State, e.Progress = "ready", 1
	if info, err2 := os.Stat(x.Path(e.ID)); err2 == nil {
		e.Bytes = info.Size()
	} else {
		err = errors.Join(err, err2)
	}
	if err != nil {
		slog.Error("an export failed", "export", e.ID, "error", err)
		problem := "failed"
		if errors.Is(err, errNothing) {
			problem = "no_recording"
		}
		e.State, e.Problem, e.Bytes = "failed", &problem, 0
		os.Remove(x.Path(e.ID))
	}
	if err := x.Store.SaveExport(ctx, e); err != nil {
		slog.Error("cannot save an export", "error", err)
	}
}

func (x *Exports) isH265(ctx context.Context, s record.Segment) bool {
	file, err := x.Cameras.File(ctx, s)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, s.InitSize)
	n, _ := io.ReadFull(file, head)
	return bytes.Contains(head[:n], []byte("hvc1"))
}

func (x *Exports) fetch(ctx context.Context, s record.Segment, to string) error {
	in, err := x.Cameras.File(ctx, s)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o750); err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

var errNothing = errors.New("there is no recording at this time")

func (x *Exports) make(ctx context.Context, e model.Export) error {
	segments, err := x.Cameras.Segments(ctx, e.CameraID, e.From, e.To)
	if err != nil {
		return err
	}
	var list bytes.Buffer
	var length time.Duration
	for _, s := range segments {
		length += s.End.Sub(s.Start)
	}
	length = min(length, e.To.Sub(e.From))
	// ffmpeg reads only from this PC, so what is on the NAS comes here first.
	folder := filepath.Join(x.Folder, e.ID+".files")
	defer os.RemoveAll(folder)
	here := map[string]string{}
	for i, s := range segments {
		here[s.Path] = filepath.Join(x.Cameras.Folder, s.Path)
		if s.Archived {
			here[s.Path] = filepath.Join(folder, strconv.Itoa(i)+".mp4")
			if err := x.fetch(ctx, s, here[s.Path]); err != nil {
				return err
			}
		}
	}
	n, err := record.Playlist(&list, segments, e.From, e.To, func(s record.Segment) string { return "file:" + here[s.Path] })
	if err != nil {
		return err
	}
	if n == 0 {
		return errNothing
	}
	input, output := filepath.Join(x.Folder, e.ID+".m3u8"), filepath.Join(x.Folder, e.ID+".part")
	if err := os.WriteFile(input, list.Bytes(), 0o600); err != nil {
		return err
	}
	defer os.Remove(input)
	// ffmpeg may write into this file, but not make one.
	if err := os.WriteFile(output, nil, 0o640); err != nil {
		return err
	}
	defer os.Remove(output)
	args := []string{"-n", "10", "ffmpeg", "-v", "error", "-nostdin", "-y", "-protocol_whitelist", "file", "-allowed_extensions", "ALL", "-extension_picky", "0"}
	if e.Timelapse > 1 {
		if e.Timelapse >= 10 {
			args = append(args, "-skip_frame", "nokey") // a key frame each second or two is enough, and very much faster
		}
		length /= time.Duration(e.Timelapse)
		args = append(args, "-i", input, "-an", "-vf", fmt.Sprintf("setpts=(PTS-STARTPTS)/%d,fps=30", e.Timelapse), "-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-pix_fmt", "yuv420p", "-threads", "2")
	} else {
		args = append(args, "-i", input, "-map", "0:v:0", "-map", "0:a:0?", "-c", "copy")
		if x.isH265(ctx, segments[0]) {
			args = append(args, "-tag:v", "hvc1") // the only name of H.265 that iPhones play
		}
	}
	args = append(args, "-movflags", "+faststart", "-f", "mp4", "-progress", "pipe:1", output)
	cmd := exec.CommandContext(ctx, "nice", args...)
	var problem bytes.Buffer
	cmd.Stderr = &problem
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := jail.Start(cmd, jail.Files{Read: append(slices.Collect(maps.Values(here)), input), Write: []string{output}}); err != nil {
		return err
	}
	for lines := bufio.NewScanner(out); lines.Scan(); {
		if text, ok := strings.CutPrefix(lines.Text(), "out_time_us="); ok {
			if at, err := strconv.ParseInt(text, 10, 64); err == nil && at > 0 {
				x.mutex.Lock()
				x.status[e.ID] = min(float64(at)/float64(length.Microseconds()+1), 0.99)
				x.mutex.Unlock()
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%w: %.500s", err, problem.String())
	}
	return safefile.Rename(output, x.Path(e.ID))
}
