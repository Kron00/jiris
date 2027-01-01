package watch

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/jpeg"
	"os"
)

// The picture of an event is replaced by a better one while phones fetch it. So its box is in the same
// file, as a comment, and always belongs to the picture that somebody got.
const boxComment = "jiris-box "

// withBox writes a box into a JPEG file. Other programs ignore it.
func withBox(picture []byte, box []float64) []byte {
	if len(box) != 4 || len(picture) < 6 {
		return picture
	}
	at := 2
	if picture[2] == 0xff && picture[3] == 0xe0 { // JFIF wants to be first
		at += 2 + int(binary.BigEndian.Uint16(picture[4:]))
	}
	if at > len(picture) {
		return picture
	}
	text := fmt.Sprintf("%s%.4f,%.4f,%.4f,%.4f", boxComment, box[0], box[1], box[2], box[3])
	comment := append(binary.BigEndian.AppendUint16([]byte{0xff, 0xfe}, uint16(len(text)+2)), text...)
	return bytes.Join([][]byte{picture[:at], comment, picture[at:]}, nil)
}

// BoxOf reads the box from the picture of an event: "x,y,width,height", 0 to 1. It is "" when the picture has none.
func BoxOf(file *os.File) string {
	head := make([]byte, 1024)
	n, _ := file.ReadAt(head, 0)
	return BoxOfBytes(head[:n])
}

// BoxOfBytes reads the box comment from the start of a JPEG byte slice.
func BoxOfBytes(head []byte) string {
	if len(head) > 1024 {
		head = head[:1024]
	}
	for at := 2; at+4 <= len(head) && head[at] == 0xff && head[at+1] != 0xda; {
		end := at + 2 + int(binary.BigEndian.Uint16(head[at+2:]))
		if end > len(head) {
			break
		}
		if text, ok := bytes.CutPrefix(head[at+4:end], []byte(boxComment)); ok && head[at+1] == 0xfe {
			return string(text)
		}
		at = end
	}
	return ""
}

// fit looks for the object again in the sharp picture. The small and the sharp video of a camera do
// not have the same delay, so the old box can be beside somebody who walks.
func (w *Watcher) fit(ctx context.Context, sharp []byte, label string, box []float64) []float64 {
	if len(box) != 4 || w.Detector == nil {
		return box
	}
	picture, err := jpeg.Decode(bytes.NewReader(sharp))
	if err != nil {
		return box
	}
	width, height := w.size()
	found, err := w.Detector.Find(ctx, width, height, shrink(picture, width, height))
	if err != nil {
		return box
	}
	old, best, near := [4]float64(box), box, 1.0
	for _, b := range found {
		if at, ok := tidy(b.Box); ok && group(b.Label) == group(label) && b.Score >= 0.3 {
			if far := distance(old, at); far < near {
				best, near = at[:], far
			}
		}
	}
	return best
}

// shrink stretches a picture to a size, as RGB. Each new pixel is the mean of a few old ones.
func shrink(from image.Image, width, height int) []byte {
	const steps = 3
	size := from.Bounds()
	rgb := make([]byte, 0, width*height*3)
	for y := range height {
		for x := range width {
			var r, g, b uint32
			for i := range steps * steps {
				px := size.Min.X + (x*steps+i%steps)*size.Dx()/(width*steps)
				py := size.Min.Y + (y*steps+i/steps)*size.Dy()/(height*steps)
				r1, g1, b1, _ := from.At(px, py).RGBA()
				r, g, b = r+r1>>8, g+g1>>8, b+b1>>8
			}
			rgb = append(rgb, byte(r/(steps*steps)), byte(g/(steps*steps)), byte(b/(steps*steps)))
		}
	}
	return rgb
}
