package watch

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/strip"
)

func (w *Watcher) strips(c model.Camera) bool { return w.Strips != nil && c.Record.Mode != "off" }

// small is the filter of ffmpeg that takes one picture every two seconds. The small stream of many cameras
// is squeezed, so the picture gets the shape of the large one.
func (w *Watcher) small(id string, width, height int) string {
	if s := w.Cameras.Status(id); s.Width > 0 && s.Height > 0 {
		width, height = s.Width, s.Height
	}
	wide := min(strip.Width, width)
	return fmt.Sprintf(`select=isnan(prev_selected_t)+gte(t-prev_selected_t\,%.2f),scale=%d:%d:flags=area:out_range=pc,format=yuvj420p`,
		strip.Every.Seconds()-0.05, wide/2*2, max(wide*height/width/2*2, 2))
}

// keepStrip reads JPEGs that follow each other. The end of one is clear: in the data of a JPEG, no FF comes
// before D9.
func (w *Watcher) keepStrip(id string, in *os.File) {
	defer in.Close()
	r, said := bufio.NewReaderSize(in, 64<<10), false
	var picture bytes.Buffer
	for {
		piece, err := r.ReadSlice(0xd9)
		picture.Write(piece)
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return
		}
		all := picture.Bytes()
		if picture.Len() > 1<<20 { // not a JPEG
			io.Copy(io.Discard, in)
			return
		}
		if err != nil || len(all) < 4 || all[len(all)-2] != 0xff {
			continue
		}
		if err := w.Strips.Add(id, time.Now(), all); err != nil && !said {
			said = true
			slog.Warn("cannot keep the small pictures for scrubbing", "camera", id, "error", err)
		}
		picture.Reset()
	}
}
