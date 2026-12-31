package media

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"sync"

	"github.com/Kron00/jiris/internal/jail"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
)

// Many cameras send G.711, the sound of telephones. Files and HLS cannot hold it, so ffmpeg makes
// AAC of it. WebRTC takes the original.
const (
	aacRate  = 16000
	aacFrame = 1024
)

// soundConfig describes the AAC that toAAC makes.
var soundConfig = mpeg4audio.AudioSpecificConfig{Type: mpeg4audio.ObjectTypeAACLC, SampleRate: aacRate, ChannelConfig: 1, ChannelCount: 1}

type sound struct{ data []byte }

// toAAC starts ffmpeg. put never waits. frame gets the AAC with its time in samples since the first put.
// When ffmpeg fails there is only no sound.
func toAAC(ctx context.Context, running *sync.WaitGroup, format string, rate, channels int, frame func(pts int64, unit []byte)) (put func([]byte)) {
	queue := make(chan sound, 100)
	running.Go(func() {
		cmd := exec.CommandContext(ctx, "nice", "-n", "5", "ffmpeg", "-v", "error", "-nostdin", "-fflags", "nobuffer", "-probesize", "32", "-analyzeduration", "0",
			"-f", format, "-ar", strconv.Itoa(rate), "-ch_layout", map[bool]string{true: "stereo", false: "mono"}[channels == 2], "-i", "pipe:0",
			"-ac", "1", "-ar", strconv.Itoa(aacRate), "-c:a", "aac", "-b:a", "32k", "-flush_packets", "1", "-f", "adts", "pipe:1")
		in, err1 := cmd.StdinPipe()
		out, err2 := cmd.StdoutPipe()
		if err1 != nil || err2 != nil || jail.Start(cmd, jail.Files{}) != nil {
			slog.Error("no sound: ffmpeg does not start")
			return
		}
		go func() {
			defer in.Close()
			for {
				select {
				case <-ctx.Done():
					return
				case s := <-queue:
					if _, err := in.Write(s.data); err != nil {
						return
					}
				}
			}
		}()
		reader := bufio.NewReader(out)
		for n := int64(0); ; n++ {
			unit, err := readADTS(reader)
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn("the sound of a camera stopped", "error", err)
				}
				cmd.Cancel()
				cmd.Wait()
				return
			}
			frame(n*aacFrame, unit)
		}
	})
	return func(data []byte) {
		select {
		case queue <- sound{data: data}:
		default: // ffmpeg hangs
		}
	}
}

// readADTS reads one AAC frame without its header.
func readADTS(r *bufio.Reader) ([]byte, error) {
	var header [7]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	size := int(header[3]&3)<<11 | int(header[4])<<3 | int(header[5])>>5
	skip := 0
	if header[1]&1 == 0 { // with a checksum
		skip = 2
	}
	if header[0] != 0xff || header[1]&0xf0 != 0xf0 || size <= 7+skip {
		return nil, io.ErrUnexpectedEOF
	}
	unit := make([]byte, size-7)
	_, err := io.ReadFull(r, unit)
	return unit[skip:], err
}
