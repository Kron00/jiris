package strip

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func always(time.Time) bool { return true }

func jpeg(n byte) []byte { return append(bytes.Repeat([]byte{n}, 100), 0xff, 0xd9) }

func (s *Strips) all(t *testing.T, from, to time.Time, every time.Duration) (at []time.Time, first []byte) {
	t.Helper()
	err := s.Read("door", from, to, every, always, func(when time.Time, data []byte) error {
		at, first = append(at, when), append(first, data[2])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return at, first
}

func TestStrips(t *testing.T) {
	s := &Strips{Folder: t.TempDir()}
	start := time.Date(2026, 1, 1, 9, 59, 0, 0, time.UTC)
	for i := range 60 {
		data := jpeg(byte(i))
		data[0], data[1] = 0xff, 0xd8
		if err := s.Add("door", start.Add(time.Duration(i)*2*time.Second), data); err != nil {
			t.Fatal(err)
		}
	}
	// Over the border of two hours, one for each step.
	at, first := s.all(t, start, start.Add(time.Hour), 20*time.Second)
	if len(at) != 6 || first[1] != 10 || !at[5].Equal(start.Add(100*time.Second)) {
		t.Fatal(at, first)
	}
	if at, _ := s.all(t, start.Add(10*time.Second), start.Add(20*time.Second), 2*time.Second); len(at) != 5 {
		t.Fatal(at)
	}

	// A power cut: the index knows a picture that never came to the disk, and half a line.
	name := filepath.Join(s.Folder, "door", "2026-01-01", "10")
	os.Truncate(name+".jpgs", 10*102+50)
	index, _ := os.ReadFile(name + ".index")
	os.WriteFile(name+".index", index[:len(index)-5], 0o600)
	s = &Strips{Folder: s.Folder}
	last := jpeg(99)
	last[0], last[1] = 0xff, 0xd8
	if err := s.Add("door", start.Add(5*time.Minute), last); err != nil {
		t.Fatal(err)
	}
	at, first = s.all(t, start.Add(time.Minute), start.Add(time.Hour), 2*time.Second)
	if len(at) != 11 || first[10] != 99 {
		t.Fatal(at, first)
	}

	// The recordings of the first hour are gone.
	err := s.Clean(func(_ string, from, _ time.Time) (bool, error) { return from.Hour() == 10, nil })
	if err != nil {
		t.Fatal(err)
	}
	if at, _ := s.all(t, start, start.Add(time.Hour), 2*time.Second); len(at) != 11 {
		t.Fatal(at)
	}
	if err := s.Remove("door"); err != nil {
		t.Fatal(err)
	}
	if at, _ := s.all(t, start, start.Add(time.Hour), 2*time.Second); len(at) != 0 {
		t.Fatal(at)
	}
}

// The camera is not a clock: with 1.97 s from one to the next, two pictures are sometimes in one step.
func TestNoSmallPictureIsLostToRounding(t *testing.T) {
	s := &Strips{Folder: t.TempDir()}
	start := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	for i := range 100 {
		data := jpeg(byte(i))
		data[0], data[1] = 0xff, 0xd8
		if err := s.Add("door", start.Add(time.Duration(i)*1970*time.Millisecond), data); err != nil {
			t.Fatal(err)
		}
	}
	if at, _ := s.all(t, start, start.Add(time.Hour), Every); len(at) != 100 {
		t.Fatal(len(at))
	}
	if at, _ := s.all(t, start, start.Add(time.Hour), 60*time.Second); len(at) != 4 {
		t.Fatal(at)
	}
}
