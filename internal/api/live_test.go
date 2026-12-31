package api

import (
	"bytes"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/testcam"
	"github.com/pion/webrtc/v4"
)

func (b *box) addCamera(owner string, cam *testcam.Camera, more object) string {
	b.Helper()
	in := object{"name": "Live", "username": testcam.Username, "password": testcam.Password, "main": object{"url": cam.URL}, "sub": object{"url": cam.URL}}
	for key, value := range more {
		in[key] = value
	}
	var made struct{ ID string }
	b.want(201, owner, "POST", "/cameras", in, &made)
	return made.ID
}

func (b *box) picture(token, path string) (width, height int) {
	b.Helper()
	text := b.want(200, token, "GET", path, nil, nil)
	picture, err := jpeg.DecodeConfig(strings.NewReader(text))
	if err != nil {
		b.Fatal(err)
	}
	return picture.Width, picture.Height
}

// play watches a stream with ffmpeg for some seconds and counts the pictures.
func (b *box) play(address string, seconds int) (frames int, text string) {
	b.Helper()
	out, err := exec.Command("timeout", strconv.Itoa(seconds+12), "ffmpeg", "-v", "error", "-stats", "-extension_picky", "0", "-allowed_extensions", "ALL",
		"-i", address, "-t", strconv.Itoa(seconds), "-map", "0:v", "-map", "0:a?", "-f", "null", "-").CombinedOutput()
	if err != nil {
		b.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	found := regexp.MustCompile(`frame=\s*(\d+)`).FindAllStringSubmatch(string(out), -1)
	if len(found) > 0 {
		frames, _ = strconv.Atoi(found[len(found)-1][1])
	}
	return frames, string(out)
}

func testLive(t *testing.T, encoder, audio string, mimes ...string) {
	b, cam := newBox(t), testcam.StartWith(t, encoder, audio, "testsrc2=size=640x360:rate=10")
	owner := b.owner()
	id := b.addCamera(owner, cam, nil)

	if w, h := b.picture(owner, "/cameras/"+id+"/snapshot"); w != 640 || h != 360 {
		t.Fatal(w, h)
	}
	if w, h := b.picture(owner, "/cameras/"+id+"/snapshot?width=320"); w != 320 || h != 180 {
		t.Fatal(w, h)
	}

	// An address with a media token, as AVPlayer needs it.
	var media struct{ Token string }
	b.want(200, owner, "POST", "/media-token", nil, &media)
	query := "access_token=" + url.QueryEscape(media.Token)
	for _, stream := range []string{"main", "sub"} {
		frames, text := b.play(b.url+"/api/v1/cameras/"+id+"/live/index.m3u8?stream="+stream+"&"+query, 3)
		if frames < 25 {
			t.Fatalf("%s: %d frames\n%s", stream, frames, text)
		}
	}
	if out, err := exec.Command("timeout", "20", "ffprobe", "-v", "error", "-extension_picky", "0", "-allowed_extensions", "ALL", "-show_entries", "stream=codec_name", "-of", "csv=p=0",
		b.url+"/api/v1/cameras/"+id+"/live/index.m3u8?"+query).CombinedOutput(); err != nil || !strings.Contains(string(out), "aac") {
		t.Errorf("no sound over HLS: %v %s", err, out)
	}
	b.staysPrivate("/cameras/" + id + "/live/index.m3u8?" + query)
	// It is for watching only.
	b.want(401, "", "GET", "/cameras?"+query, nil, nil)
	b.want(401, "", "GET", "/cameras/"+id+"/snapshot?"+query, nil, nil)
	b.want(401, media.Token, "GET", "/cameras", nil, nil)
	b.want(401, "", "GET", "/cameras/"+id+"/live/index.m3u8?access_token="+url.QueryEscape(media.Token+"x"), nil, nil)

	// The recording plays with it too, and a picture of the past works.
	between := "from=" + url.QueryEscape(time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)) + "&to=" + url.QueryEscape(time.Now().UTC().Add(time.Minute).Format(time.RFC3339))
	if frames, text := b.play(b.url+"/api/v1/cameras/"+id+"/recording/index.m3u8?"+between+"&"+query, 3); frames < 25 {
		t.Fatalf("%d frames\n%s", frames, text)
	}
	at := time.Now().UTC().Add(-5 * time.Second).Format(time.RFC3339Nano)
	if w, _ := b.picture(owner, "/cameras/"+id+"/snapshot?at="+url.QueryEscape(at)); w != 640 {
		t.Fatal(w)
	}

	b.call(owner, id, mimes...)
	b.exports(owner, id, encoder)

	// Signing out ends the media token.
	var agent newToken
	b.want(201, owner, "POST", "/tokens", object{"name": "x", "role": "viewer"}, &agent)
	b.want(200, agent.Token, "POST", "/media-token", nil, &media)
	live := "/cameras/" + id + "/live/index.m3u8?access_token=" + url.QueryEscape(media.Token)
	b.want(200, "", "GET", live, nil, nil)
	b.want(204, agent.Token, "POST", "/logout", nil, nil)
	b.want(401, "", "GET", live, nil, nil)
}

// exports makes a normal file and a timelapse of what was recorded until now.
func (b *box) exports(token, id, encoder string) {
	b.Helper()
	to := time.Now().UTC()
	in := object{"camera_id": id, "from": to.Add(-6 * time.Second), "to": to, "name": "Door: 1/2"}
	var normal, fast model.Export
	b.want(202, token, "POST", "/exports", in, &normal)
	in["timelapse"] = 2
	b.want(202, token, "POST", "/exports", in, &fast)
	for deadline := time.Now().Add(30 * time.Second); normal.State == "working" || fast.State == "working"; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			b.Fatal("the exports are not ready", normal, fast)
		}
		b.want(200, token, "GET", "/exports/"+normal.ID, nil, &normal)
		b.want(200, token, "GET", "/exports/"+fast.ID, nil, &fast)
	}
	if normal.State != "ready" || fast.State != "ready" || normal.Bytes == 0 || normal.Progress != 1 {
		b.Fatalf("%+v\n%+v", normal, fast)
	}
	for _, e := range []model.Export{normal, fast} {
		path := b.TempDir() + "/x.mp4"
		os.WriteFile(path, []byte(b.want(200, token, "GET", "/exports/"+e.ID+"/file", nil, nil)), 0o600)
		out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_tag_string:format=duration", "-of", "default=nk=1:nw=1", path).CombinedOutput()
		if err != nil {
			b.Fatal(string(out))
		}
		lines := strings.Fields(string(out))
		seconds, _ := strconv.ParseFloat(lines[len(lines)-1], 64)
		if e.ID == normal.ID && (seconds < 4.5 || seconds > 8.5) || e.ID == fast.ID && (seconds < 2.2 || seconds > 4.5) {
			b.Errorf("timelapse %d has %.1f s", e.Timelapse, seconds)
		}
		if e.ID == normal.ID && encoder == "libx265" && lines[0] != "hvc1" {
			b.Error("an iPhone does not play this", lines)
		}
		if text, err := exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", path, "-f", "null", "-").CombinedOutput(); err != nil {
			b.Errorf("the file is broken: %s", text)
		}
	}
	b.want(204, token, "DELETE", "/exports/"+normal.ID, nil, nil)
	b.want(404, token, "GET", "/exports/"+normal.ID+"/file", nil, nil)
	if _, err := os.Stat(b.server.Exports.Path(normal.ID)); err == nil {
		b.Error("the file is still there")
	}
}

// staysPrivate follows a playlist down to the video. No answer on the way may be kept by Cloudflare.
func (b *box) staysPrivate(path string) {
	b.Helper()
	r, err := http.Get(b.url + "/api/v1" + path)
	if err != nil {
		b.Fatal(err)
	}
	defer r.Body.Close()
	text, _ := io.ReadAll(r.Body)
	if cache := r.Header.Get("Cache-Control"); r.StatusCode != 200 || cache != "no-store" {
		b.Fatal(path, r.Status, cache)
	}
	if !strings.Contains(path, ".m3u8") {
		return
	}
	folder := path[:strings.LastIndex(strings.SplitN(path, "?", 2)[0], "/")+1]
	for line := range strings.Lines(string(text)) {
		if init := regexp.MustCompile(`EXT-X-MAP:URI="([^"]+)"`).FindStringSubmatch(line); init != nil {
			b.staysPrivate(folder + init[1])
		} else if !strings.HasPrefix(line, "#") && strings.TrimSpace(line) != "" {
			b.staysPrivate(folder + strings.TrimSpace(line))
		}
	}
}

// call watches over WebRTC like the app does.
func (b *box) call(token, id string, mimes ...string) {
	b.Helper()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		b.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		b.Fatal(err)
	}
	if len(mimes) > 1 {
		if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			b.Fatal(err)
		}
	}
	packets, got := make(chan string, 1000), map[string]int{}
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			if _, _, err := track.ReadRTP(); err != nil {
				return
			}
			select {
			case packets <- track.Codec().MimeType:
			default:
			}
		}
	})
	offer, _ := pc.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(offer)
	<-gathered
	r, _ := http.NewRequest("POST", b.url+"/api/v1/cameras/"+id+"/live/whep", bytes.NewReader([]byte(pc.LocalDescription().SDP)))
	r.Header.Set("Authorization", "Bearer "+token)
	w, err := http.DefaultClient.Do(r)
	if err != nil {
		b.Fatal(err)
	}
	answer, _ := io.ReadAll(w.Body)
	w.Body.Close()
	if w.StatusCode != 201 {
		b.Fatal(w.Status, string(answer))
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: string(answer)}); err != nil {
		b.Fatal(err)
	}
	enough := func() bool {
		for _, mime := range mimes {
			if got[mime] < 30 {
				return false
			}
		}
		return true
	}
	for deadline := time.After(10 * time.Second); !enough(); {
		select {
		case codec := <-packets:
			got[codec]++
		case <-deadline:
			b.Fatalf("not enough over WebRTC: %v", got)
		}
	}
	b.want(204, token, "DELETE", strings.TrimPrefix(w.Header.Get("Location"), "/api/v1"), nil, nil)
	b.want(404, token, "DELETE", strings.TrimPrefix(w.Header.Get("Location"), "/api/v1"), nil, nil)
}

func TestLiveH264(t *testing.T) { testLive(t, "libx264", "aac", webrtc.MimeTypeH264) }
func TestLiveH265(t *testing.T) {
	testLive(t, "libx265", "pcm_mulaw", webrtc.MimeTypeH265, webrtc.MimeTypePCMU)
}

func TestACameraThatIsOffSaysSo(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	var made struct{ ID string }
	b.want(201, owner, "POST", "/cameras", object{"name": "Off", "enabled": false, "main": object{"url": "rtsp://192.0.2.7/one"}}, &made)
	for _, path := range []string{"/snapshot", "/live/index.m3u8"} {
		if text := b.want(503, owner, "GET", "/cameras/"+made.ID+path, nil, nil); !strings.Contains(text, "camera_offline") {
			t.Fatal(text)
		}
	}
}

func TestSettingsKeepSecretsAndCanBeUndone(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	token := "eyJ" + strings.Repeat("a", 60)
	b.want(422, owner, "PATCH", "/settings", object{"remote": object{"enabled": true}}, nil)
	b.want(422, owner, "PATCH", "/settings", object{"timezone": "Mars/Base"}, nil)
	text := b.want(200, owner, "PATCH", "/settings", object{"timezone": "America/Chicago", "email": object{"host": "mail.example.com", "from": "a@example.com", "password": "mailsecret"},
		"remote": object{"enabled": true, "address": "jiris.example.com", "tunnel_token": token}}, nil)
	// A later change does not lose what it does not name.
	text += b.want(200, owner, "PATCH", "/settings", object{"name": "Home", "email": object{"port": 25}}, nil)
	text += b.want(200, owner, "GET", "/settings", nil, nil)
	text += b.want(200, owner, "GET", "/changes", nil, nil)
	if strings.Contains(text, token) || strings.Contains(text, "mailsecret") {
		t.Fatal("a secret came out", text)
	}
	last := b.applied[len(b.applied)-1]
	if last.Remote.TunnelToken != token || last.Email.Password != "mailsecret" || last.Email.Port != 25 || last.Name != "Home" || last.Timezone != "America/Chicago" {
		t.Fatalf("%+v %+v", last, last.Email)
	}
	var code struct{ Link string }
	b.want(201, owner, "POST", "/pairing-codes", object{}, &code)
	if !strings.Contains(code.Link, "host=jiris.example.com") {
		t.Fatal(code.Link)
	}
	var history struct{ Changes []struct{ ID string } }
	b.want(200, owner, "GET", "/changes", nil, &history)
	b.want(204, owner, "POST", "/changes/"+history.Changes[0].ID+"/undo", nil, nil)
	b.want(204, owner, "POST", "/changes/"+history.Changes[1].ID+"/undo", nil, nil)
	if last := b.applied[len(b.applied)-1]; last.Remote.Enabled || last.Name != "test" {
		t.Fatalf("undo did not turn off the tunnel: %+v", last)
	}
}
