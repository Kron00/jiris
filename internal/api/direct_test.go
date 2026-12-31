package api

import (
	"encoding/binary"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/direct"
	"github.com/Kron00/jiris/internal/testcam"
)

// slow is far below what WebRTC and HLS need, and still works while other tests use the processor.
const slow = 600 * time.Millisecond

type entry struct {
	kind, flags byte
	at          time.Time
	data        []byte
	came        time.Duration
}

// follow reads a direct stream until enough says so, or until it ends.
func (b *box) follow(token, path string, enough func([]entry) bool) []entry {
	b.Helper()
	r, _ := http.NewRequestWithContext(b.Context(), "GET", b.url+"/api/v1"+path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	began := time.Now()
	w, err := http.DefaultClient.Do(r)
	if err != nil {
		b.Fatal(err)
	}
	defer w.Body.Close()
	if w.StatusCode != 200 || w.Header.Get("Content-Type") != direct.Type || w.Header.Get("Cache-Control") != "no-store" {
		text, _ := io.ReadAll(w.Body)
		b.Fatal(path, w.Status, w.Header, string(text))
	}
	var list []entry
	for {
		var head [direct.Head]byte
		if _, err := io.ReadFull(w.Body, head[:]); err == io.EOF {
			return list
		} else if err != nil {
			b.Fatal(err)
		}
		e := entry{kind: head[0], flags: head[1], at: time.UnixMicro(int64(binary.BigEndian.Uint64(head[8:]))), data: make([]byte, binary.BigEndian.Uint32(head[4:]))}
		if _, err := io.ReadFull(w.Body, e.data); err != nil {
			b.Fatal(err)
		}
		e.came = time.Since(began)
		list = append(list, e)
		if enough(list) {
			return list
		}
	}
}

// shown sorts pictures by when a phone shows them. H.265 of the test camera has B-frames.
func shown(list []entry) []entry {
	list = slices.Clone(list)
	slices.SortFunc(list, func(a, b entry) int { return a.at.Compare(b.at) })
	return list[:len(list)-4] // those before the last ones can still be on the way
}

func of(list []entry, kind byte) (found []entry) {
	for _, e := range list {
		if e.kind == kind {
			found = append(found, e)
		}
	}
	return found
}

// decodes gives the pictures to ffmpeg, as the decoder of the phone gets them.
func decodes(t *testing.T, list []entry) int {
	t.Helper()
	var in strings.Builder
	format := "h264"
	for _, e := range list {
		size := 4
		data := e.data
		switch e.kind {
		case direct.VideoSettings:
			if string(data[:4]) == "hvc1" {
				format = "hevc"
			}
			size, data = 2, data[4:]
		case direct.Picture:
		default:
			continue
		}
		for len(data) > 0 {
			n := int(data[size-2])<<8 | int(data[size-1])
			if size == 4 {
				n = int(binary.BigEndian.Uint32(data))
			}
			in.WriteString("\x00\x00\x00\x01")
			in.Write(data[size : size+n])
			data = data[size+n:]
		}
	}
	cmd := exec.Command("ffmpeg", "-v", "error", "-xerror", "-f", format, "-i", "pipe:0", "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "gray", "-vf", "scale=16:16", "pipe:1")
	cmd.Stdin = strings.NewReader(in.String())
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return len(out) / 256
}

// testDirect also gets how many pictures at the start may need one from before the key frame. The H.265 of
// ffmpeg has such pictures (RASL). A decoder leaves them out.
func testDirect(t *testing.T, encoder string, leading int) {
	b, cam := newBox(t), testcam.StartWith(t, encoder, "aac", "testsrc2=size=640x360:rate=10")
	owner := b.owner()
	id := b.addCamera(owner, cam, object{"sub": nil, "audio": true})
	b.picture(owner, "/cameras/"+id+"/snapshot?width=64") // it runs
	time.Sleep(1500 * time.Millisecond)

	// Live: the picture is there at once, although nobody watched before.
	live := b.follow(owner, "/cameras/"+id+"/live/stream?audio=true", func(l []entry) bool { return len(of(l, direct.Picture)) == 30 && len(of(l, direct.Sound)) > 5 })
	pictures := of(live, direct.Picture)
	if live[0].kind != direct.VideoSettings || pictures[0].flags != direct.Key || pictures[0].came > slow {
		t.Fatal("no key frame at once:", live[0].kind, pictures[0].flags, pictures[0].came)
	}
	if n := decodes(t, live); n < len(pictures)-leading || n > len(pictures) {
		t.Fatal("ffmpeg decoded", n, "of", len(pictures))
	}
	if sound := of(live, direct.SoundSettings); len(sound) != 1 || string(sound[0].data[:4]) != "aac " {
		t.Fatal(sound)
	}
	for i, p := range shown(pictures)[1:] {
		if step := p.at.Sub(shown(pictures)[i].at); step < 50*time.Millisecond || step > 150*time.Millisecond {
			t.Fatal("uneven", step)
		}
	}
	if late := time.Since(pictures[len(pictures)-1].at); late.Abs() > 500*time.Millisecond {
		t.Fatal("the newest picture is from", late)
	}

	// A recording, from a moment between two key frames, over the border of two files (3 s).
	time.Sleep(3 * time.Second)
	from := pictures[14].at
	at := "?from=" + url.QueryEscape(from.UTC().Format(time.RFC3339Nano))
	play := b.follow(owner, "/cameras/"+id+"/recording/stream"+at+"&audio=true", func(l []entry) bool { return len(of(l, direct.Picture)) == 60 })
	pictures = of(play, direct.Picture)
	if pictures[0].flags != direct.Key || pictures[0].at.After(from.Add(time.Duration(leading)*100*time.Millisecond)) || from.Sub(pictures[0].at) > 1500*time.Millisecond || pictures[0].came > slow {
		t.Fatal("it does not start at the key frame:", pictures[0].flags, from.Sub(pictures[0].at), pictures[0].came)
	}
	if n := decodes(t, play); n < 60-leading || n > 60 {
		t.Fatal("ffmpeg decoded", n)
	}
	for i, p := range shown(pictures)[1:] {
		if step := p.at.Sub(shown(pictures)[i].at); step < 20*time.Millisecond || step > 300*time.Millisecond {
			t.Fatal("a hole at", i, step)
		}
	}
	if len(of(play, direct.Sound)) < 20 {
		t.Fatal("no sound")
	}
	// Three seconds and the part after them come early, the rest as fast as it plays.
	if last := pictures[59]; last.came < last.at.Sub(from)-4300*time.Millisecond || pictures[20].came > 2*slow {
		t.Fatal(last.came, last.at.Sub(from), pictures[20].came)
	}

	still := b.follow(owner, "/cameras/"+id+"/recording/stream"+at+"&still=true", func([]entry) bool { return false })
	if len(still) != 2 || still[1].flags != direct.Key || !still[1].at.Equal(pictures[0].at) {
		t.Fatal("not one still:", len(still))
	}
	fast := b.follow(owner, "/cameras/"+id+"/recording/stream"+at+"&speed=16", func(l []entry) bool { return len(of(l, direct.Picture)) == 4 })
	for _, p := range of(fast, direct.Picture) {
		if p.flags != direct.Key {
			t.Fatal("not only key frames")
		}
	}
	b.want(404, owner, "GET", "/cameras/"+id+"/recording/stream?from=2099-01-01T00:00:00Z", nil, nil)
	b.want(422, owner, "GET", "/cameras/"+id+"/recording/stream"+at+"&speed=NaN", nil, nil)
	b.want(422, owner, "GET", "/cameras/"+id+"/recording/stream?from=yesterday", nil, nil)
}

func TestDirectH264(t *testing.T) { t.Parallel(); testDirect(t, "libx264", 0) }
func TestDirectH265(t *testing.T) { t.Parallel(); testDirect(t, "libx265", 3) }

func TestSmallPicturesForScrubbing(t *testing.T) {
	t.Parallel()
	b, cam := newBox(t), testcam.StartWith(t, "libx264", "", "testsrc2=size=640x480:rate=15")
	b.server.Watcher.Strips = b.server.Strips
	owner := b.owner()
	began := time.Now()
	id := b.addCamera(owner, cam, object{"motion": object{"enabled": false}, "detect": object{"enabled": false}})
	path := func(every string) string {
		return "/cameras/" + id + "/recording/strip?from=" + began.UTC().Add(-time.Minute).Format(time.RFC3339) + "&to=" + began.UTC().Add(time.Minute).Format(time.RFC3339) + "&every=" + every
	}
	all := func([]entry) bool { return false }
	var list []entry
	for len(list) < 4 {
		if time.Since(began) > 25*time.Second {
			t.Fatal("only", len(list))
		}
		time.Sleep(500 * time.Millisecond)
		list = b.follow(owner, path("2"), all)
	}
	for i, e := range list {
		if e.kind != direct.Small || !strings.HasPrefix(string(e.data), "\xff\xd8") {
			t.Fatal(e.kind)
		}
		if i > 0 && (e.at.Sub(list[i-1].at) < 1500*time.Millisecond || e.at.Sub(list[i-1].at) > 3*time.Second) {
			t.Error("not every two seconds:", e.at.Sub(list[i-1].at))
		}
	}
	if few := b.follow(owner, path("60"), all); len(few) == 0 || len(few) > 2 || !few[0].at.Equal(list[0].at) {
		t.Fatal("not one for each minute:", len(few))
	}
	b.want(422, owner, "GET", path("1"), nil, nil)
	b.want(422, owner, "GET", "/cameras/"+id+"/recording/strip?from=2027-01-01T00:00:00Z&to=2027-01-02T00:00:00Z&every=2", nil, nil)
	b.want(204, owner, "DELETE", "/cameras/"+id+"?recordings=true", nil, nil)
	if files := files(t, filepath.Join(b.folder, "strips")); files != 0 {
		t.Fatal("the pictures of a deleted camera are still there:", files)
	}
}

func TestOnePhoneCannotTakeAllStreams(t *testing.T) {
	b := newBox(t)
	session, err := b.server.Access.Check(t.Context(), b.owner())
	if err != nil {
		t.Fatal(err)
	}
	var ends []func()
	for range maxOwnStreams {
		done, err := b.server.watching(session)
		if err != nil {
			t.Fatal(err)
		}
		ends = append(ends, done)
	}
	if _, err := b.server.watching(session); err == nil {
		t.Fatal("no limit")
	}
	for _, done := range ends {
		done()
	}
	if len(b.server.streams) != 0 {
		t.Fatal(b.server.streams)
	}
}
