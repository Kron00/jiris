// Package strip keeps small pictures of each camera, for scrubbing through the recordings. They stay on the
// disk of the PC, also when the recordings are on the NAS. Losing some does no harm.
package strip

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Every is how often a picture is kept.
const Every = 2 * time.Second

// Width is how wide the pictures are.
const Width = 480

// Strips has two files for each hour of a camera: the pictures one after the other, and an index with
// the time, the place and the size of each one.
type Strips struct {
	Folder string

	mutex sync.Mutex
	open  map[string]*hour
}

type hour struct {
	start           time.Time
	pictures, index *os.File
	size            int64
}

const (
	line = 16 // bytes of one picture in the index
	most = 1 << 20
)

func (h *hour) close() {
	h.pictures.Close()
	h.index.Close()
}

func (s *Strips) name(camera string, at time.Time) string {
	return filepath.Join(s.Folder, camera, at.UTC().Format("2006-01-02"), at.UTC().Format("15"))
}

// Add keeps a picture.
func (s *Strips) Add(camera string, at time.Time, jpeg []byte) error {
	if len(jpeg) < 4 || len(jpeg) > most {
		return errors.New("not a small picture")
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	h, start := s.open[camera], at.UTC().Truncate(time.Hour)
	if h == nil || !h.start.Equal(start) {
		if h != nil {
			h.close()
			delete(s.open, camera)
		}
		name := s.name(camera, at)
		if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
			return err
		}
		pictures, err := os.OpenFile(name+".jpgs", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o640)
		if err != nil {
			return err
		}
		index, err := os.OpenFile(name+".index", os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o640)
		if err != nil {
			pictures.Close()
			return err
		}
		h = &hour{start: start, pictures: pictures, index: index}
		if info, err := pictures.Stat(); err == nil {
			h.size = info.Size()
		}
		if info, err := index.Stat(); err == nil && info.Size()%line != 0 { // the power went off in the middle of a line
			index.Truncate(info.Size() / line * line)
		}
		if s.open == nil {
			s.open = map[string]*hour{}
		}
		s.open[camera] = h
	}
	n, err := h.pictures.Write(jpeg)
	place := h.size
	h.size += int64(n)
	if err != nil {
		return err
	}
	entry := binary.LittleEndian.AppendUint64(nil, uint64(at.UnixMilli()))
	entry = binary.LittleEndian.AppendUint32(entry, uint32(place))
	entry = binary.LittleEndian.AppendUint32(entry, uint32(len(jpeg)))
	_, err = h.index.Write(entry)
	return err
}

// Read gives the first picture of each step between from and to, and all of them when a step is as short as
// Every: they do not come at the exact second, so two can be in one step. wanted says if a moment may be shown.
func (s *Strips) Read(camera string, from, to time.Time, every time.Duration, wanted func(time.Time) bool, each func(time.Time, []byte) error) error {
	step := every.Milliseconds()
	last := int64(-1)
	for start := from.UTC().Truncate(time.Hour); start.Before(to); start = start.Add(time.Hour) {
		index, err := os.ReadFile(s.name(camera, start) + ".index")
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		pictures, err := os.Open(s.name(camera, start) + ".jpgs")
		if err != nil {
			continue
		}
		err = func() error {
			defer pictures.Close()
			for ; len(index) >= line; index = index[line:] {
				ms := int64(binary.LittleEndian.Uint64(index))
				at := time.UnixMilli(ms).UTC()
				if at.Before(from) || !at.Before(to) || every > Every && ms/step <= last || !wanted(at) {
					continue
				}
				size := binary.LittleEndian.Uint32(index[12:])
				if size < 4 || size > most {
					continue
				}
				jpeg := make([]byte, size)
				if _, err := pictures.ReadAt(jpeg, int64(binary.LittleEndian.Uint32(index[8:]))); errors.Is(err, io.EOF) {
					continue // the index came to the disk, and the picture did not
				} else if err != nil {
					return err
				}
				if jpeg[0] != 0xff || jpeg[1] != 0xd8 || jpeg[size-2] != 0xff || jpeg[size-1] != 0xd9 {
					continue
				}
				if err := each(at, jpeg); err != nil {
					return err
				}
				last = ms / step
			}
			return nil
		}()
		if err != nil {
			return err
		}
	}
	return nil
}

// Remove deletes all pictures of a camera.
func (s *Strips) Remove(camera string) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if h := s.open[camera]; h != nil {
		h.close()
		delete(s.open, camera)
	}
	return os.RemoveAll(filepath.Join(s.Folder, filepath.Base(camera)))
}

// Clean deletes the hours without a recording. recorded says if a camera has one between two moments.
func (s *Strips) Clean(recorded func(camera string, from, to time.Time) (bool, error)) error {
	names, err := filepath.Glob(filepath.Join(s.Folder, "*", "*", "*.index"))
	if err != nil {
		return err
	}
	for _, name := range names {
		day := filepath.Dir(name)
		start, err := time.Parse("2006-01-02 15.index", filepath.Base(day)+" "+filepath.Base(name))
		if err != nil || time.Since(start) < 2*time.Hour { // the newest recording is not in the index yet
			continue
		}
		if yes, err := recorded(filepath.Base(filepath.Dir(day)), start, start.Add(time.Hour)); yes || err != nil {
			if err != nil {
				return err
			}
			continue
		}
		base := name[:len(name)-len(".index")]
		if err := errors.Join(remove(base+".jpgs"), remove(name)); err != nil {
			return err
		}
		os.Remove(day) // when it is empty
	}
	return nil
}

func remove(name string) error {
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
