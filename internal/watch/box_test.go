package watch

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func TestAPictureCarriesItsBox(t *testing.T) {
	picture := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for x := 32; x < 64; x++ {
		for y := range 48 {
			picture.Set(x, y, color.White)
		}
	}
	var plain bytes.Buffer
	if err := jpeg.Encode(&plain, picture, nil); err != nil {
		t.Fatal(err)
	}
	jfif := []byte("\xff\xe0\x00\x10JFIF\x00\x01\x02\x00\x00\x01\x00\x01\x00\x00") // ffmpeg starts with this
	withJFIF := bytes.Join([][]byte{plain.Bytes()[:2], jfif, plain.Bytes()[2:]}, nil)
	for name, data := range map[string][]byte{"go": plain.Bytes(), "ffmpeg": withJFIF} {
		read := func(data []byte) string {
			path := filepath.Join(t.TempDir(), "one.jpg")
			os.WriteFile(path, data, 0o600)
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			return BoxOf(file)
		}
		boxed := withBox(data, []float64{0.5, 0.25, 0.125, 0.0625})
		if got := read(boxed); got != "0.5000,0.2500,0.1250,0.0625" {
			t.Errorf("%s: %q", name, got)
		}
		if _, err := jpeg.Decode(bytes.NewReader(boxed)); err != nil {
			t.Errorf("%s: the picture is broken: %v", name, err)
		}
		if got := read(withBox(data, nil)); got != "" {
			t.Errorf("%s: a box from nowhere: %q", name, got)
		}
		for cut := range 40 { // a broken file is no reason to stop
			read(boxed[:cut])
			withBox(boxed[:cut], []float64{0, 0, 1, 1})
		}
	}
	rgb := shrink(picture, 8, 8)
	if len(rgb) != 8*8*3 || rgb[0] != 0 || rgb[7*3] != 255 {
		t.Error("wrong small picture", len(rgb), rgb[:24])
	}
}
