package cameras

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/record"
	"github.com/Kron00/jiris/internal/store"
	"github.com/Kron00/jiris/internal/testcam"
)

type toWriter struct {
	t *testing.T
	w *record.Writer
}

func (r toWriter) Start(tracks []*media.Track) { r.w.Start(tracks) }
func (r toWriter) Frame(f *media.Frame) {
	if err := r.w.Write(f); err != nil {
		r.t.Error(err)
	}
}

// After a power cut, what was recorded last is in the timeline at its real time.
func TestAPowerCutKeepsTheLastMinute(t *testing.T) {
	folder := t.TempDir()
	cam := testcam.Start(t, "libx264", false)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	w := &record.Writer{Folder: folder, CameraID: "door"}
	src := media.Source{URL: cam.URL, Username: testcam.Username, Password: testcam.Password}
	src.Run(ctx, toWriter{t, w})
	w.Close()
	files, _ := filepath.Glob(filepath.Join(folder, "door/*/*/*.mp4"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(folder, "door"))
	put := func(start time.Time, data []byte) string {
		path := filepath.Join(folder, record.Name("door", start))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// The disk has half of the last part.
	start := time.Date(2026, 3, 9, 8, 48, 12, 596e6, time.UTC)
	put(start, append(data, 0, 0, 9, 0, 'm', 'o', 'o', 'f', 1, 2, 3))
	empty := put(start.Add(time.Minute), data[:100])

	db, err := store.Open(filepath.Join(t.TempDir(), "jiris.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := &Manager{Store: db, Folder: folder}
	for range 2 { // the second start finds nothing to do
		if err := m.repair(t.Context()); err != nil {
			t.Fatal(err)
		}
		list, err := db.Segments(t.Context(), "door", start.Add(-24*time.Hour), start.Add(24*time.Hour))
		if err != nil || len(list) != 1 {
			t.Fatal(list, err)
		}
		if s := list[0]; !s.Start.Equal(start) || s.End.Sub(s.Start) < 2*time.Second || s.Size != int64(len(data)) {
			t.Fatalf("%v to %v, %d of %d bytes", s.Start, s.End, s.Size, len(data))
		}
	}
	if _, err := os.Stat(empty); err == nil {
		t.Error("a file without a picture is still there")
	}
}
