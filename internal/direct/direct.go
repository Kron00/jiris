// Package direct writes the stream that the app reads, see docs/stream.md.
package direct

import (
	"bufio"
	"encoding/binary"
	"net/http"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
)

// The kinds of records.
const (
	VideoSettings byte = iota + 1
	Picture
	SoundSettings
	Sound
	End
	Small
)

// The flags of a record.
const (
	Key  byte = 1
	Jump byte = 2
)

// Head is the size of the start of each record.
const Head = 16

// Type is the content type of an answer.
const Type = "application/x-jiris-stream"

// patience is how long a phone that takes nothing can hold an answer.
const patience = 15 * time.Second

// Writer writes records into an answer. The head of the answer goes out with the first one, so until then
// an error can still be an error.
type Writer struct {
	w       http.ResponseWriter
	control *http.ResponseController
	out     *bufio.Writer
}

// New makes a writer.
func New(w http.ResponseWriter) *Writer {
	return &Writer{w: w, control: http.NewResponseController(w)}
}

// Begun says if something went out already.
func (w *Writer) Begun() bool { return w.out != nil }

// Put writes one record. The parts follow each other in it.
func (w *Writer) Put(kind, flags byte, at time.Time, parts ...[]byte) error {
	size := 0
	for _, p := range parts {
		size += len(p)
	}
	w.start(kind, flags, at, size)
	for _, p := range parts {
		w.out.Write(p)
	}
	return w.check()
}

// Units writes a picture from its NAL units.
func (w *Writer) Units(flags byte, at time.Time, units [][]byte) error {
	size := 0
	for _, u := range units {
		size += 4 + len(u)
	}
	w.start(Picture, flags, at, size)
	var length [4]byte
	for _, u := range units {
		binary.BigEndian.PutUint32(length[:], uint32(len(u)))
		w.out.Write(length[:])
		w.out.Write(u)
	}
	return w.check()
}

func (w *Writer) start(kind, flags byte, at time.Time, size int) {
	if w.out == nil {
		w.w.Header().Set("Content-Type", Type)
		w.w.Header().Set("X-Accel-Buffering", "no")
		w.w.WriteHeader(http.StatusOK)
		w.out = bufio.NewWriterSize(w.w, 64<<10)
	}
	w.control.SetWriteDeadline(time.Now().Add(patience)) // a phone that is gone must not hold this forever
	var head [Head]byte
	head[0], head[1] = kind, flags
	binary.BigEndian.PutUint32(head[4:], uint32(size))
	binary.BigEndian.PutUint64(head[8:], uint64(at.UnixMicro()))
	w.out.Write(head[:])
}

// check gives the first error of the writes before: a bufio.Writer keeps it.
func (w *Writer) check() error {
	_, err := w.out.Write(nil)
	return err
}

// Flush sends what is there.
func (w *Writer) Flush() error {
	if w.out == nil {
		return nil
	}
	if err := w.out.Flush(); err != nil {
		return err
	}
	return w.control.Flush()
}

// Settings writes what a decoder needs before the first frame of a track. known is false for a codec that
// the format does not have.
func (w *Writer) Settings(at time.Time, codec codecs.Codec) (known bool, err error) {
	sets := func(name string, list ...[]byte) error {
		parts := [][]byte{[]byte(name)}
		for _, one := range list {
			parts = append(parts, binary.BigEndian.AppendUint16(nil, uint16(len(one))), one)
		}
		return w.Put(VideoSettings, 0, at, parts...)
	}
	switch c := codec.(type) {
	case *codecs.H264:
		return true, sets("avc1", c.SPS, c.PPS)
	case *codecs.H265:
		return true, sets("hvc1", c.VPS, c.SPS, c.PPS)
	case *codecs.MPEG4Audio:
		config, err := c.Config.Marshal()
		if err != nil {
			return false, nil
		}
		return true, w.Put(SoundSettings, 0, at, []byte("aac "), config)
	}
	return false, nil
}
