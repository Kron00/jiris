package record

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// Playlist writes an HLS playlist of the recordings between from and to. Each entry is a piece of a
// file that starts with a key frame. file gives the address of a file. It returns how many pieces there are.
func Playlist(w io.Writer, segments []Segment, from, to time.Time, file func(Segment) string) (int, error) {
	var body strings.Builder
	var longest time.Duration
	count := 0
	for _, seg := range segments {
		name, at, header := file(seg), seg.Start, false
		for j := 0; j < len(seg.Parts); {
			piece := seg.Parts[j]
			for j++; j < len(seg.Parts) && !seg.Parts[j].Key; j++ {
				piece.Size += seg.Parts[j].Size
				piece.Duration += seg.Parts[j].Duration
			}
			start := at
			at = at.Add(piece.Duration)
			if !at.After(from) || !start.Before(to) {
				continue
			}
			if !header {
				if count > 0 {
					body.WriteString("#EXT-X-DISCONTINUITY\n")
				}
				fmt.Fprintf(&body, "#EXT-X-MAP:URI=\"%s\",BYTERANGE=\"%d@0\"\n", name, seg.InitSize)
				fmt.Fprintf(&body, "#EXT-X-PROGRAM-DATE-TIME:%s\n", start.UTC().Format("2006-01-02T15:04:05.000Z"))
				header = true
			}
			fmt.Fprintf(&body, "#EXTINF:%.3f,\n#EXT-X-BYTERANGE:%d@%d\n%s\n", piece.Duration.Seconds(), piece.Size, piece.Offset, name)
			longest = max(longest, piece.Duration)
			count++
		}
	}
	if count == 0 {
		return 0, nil
	}
	_, err := fmt.Fprintf(w, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-TARGETDURATION:%d\n%s#EXT-X-ENDLIST\n",
		int(longest.Seconds()+0.999), body.String())
	return count, err
}
