package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/alert"
	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/export"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	"github.com/Kron00/jiris/internal/strip"
	"github.com/Kron00/jiris/internal/testcam"
	"github.com/Kron00/jiris/internal/watch"
)

const stickCode = "ABCD-EFGH-JKLM-NPQR"

type box struct {
	*testing.T
	url     string
	folder  string
	db      *store.Store
	manager *cameras.Manager
	applied []model.Settings
	server  *Server
}

func newBox(t *testing.T) *box {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "jiris.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	events, who := NewStream(), access.New(db)
	if err := who.First(ctx, stickCode); err != nil {
		t.Fatal(err)
	}
	b := &box{T: t, folder: t.TempDir(), db: db}
	b.manager = &cameras.Manager{Store: db, Folder: b.folder, Segment: 3 * time.Second, Changed: func(id string, s model.Status) {
		events.Send("camera.status", id, map[string]any{"id": id, "status": s})
	}, SubChanged: func(id string) {
		events.SendDisplay("display.sub", id)
	}}
	if err := b.manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	calls := &cameras.WebRTC{Manager: b.manager}
	if err := calls.Open(); err != nil {
		t.Fatal(err)
	}
	watcher := &watch.Watcher{Store: db, Cameras: b.manager, Folder: t.TempDir()}
	b.server = &Server{Version: "1.2.3", BoxName: "test", Store: db, Access: who, Cameras: b.manager, Events: events, WebRTC: calls, Data: t.TempDir(), Watcher: watcher,
		Exports: &export.Exports{Store: db, Cameras: b.manager, Folder: filepath.Join(b.folder, "exports")},
		Strips:  &strip.Strips{Folder: filepath.Join(b.folder, "strips")},
		Apply:   func(s model.Settings) error { b.applied = append(b.applied, s); return nil }}
	b.server.Alerts = &alert.Alerts{Store: db, Access: who, Settings: b.server.Settings, Profile: b.server.Profile, Picture: watcher.Picture}
	b.server.Alerts.Init()
	if err := errors.Join(watcher.Start(ctx), b.server.Exports.Init()); err != nil {
		t.Fatal(err)
	}
	go b.server.Exports.Run(ctx)
	server := httptest.NewServer(b.server.Handler())
	b.url = server.URL
	t.Cleanup(func() {
		cancel()
		b.manager.Wait()
		watcher.Wait()
		server.CloseClientConnections()
		server.Close()
		db.Close()
	})
	return b
}

// ask makes a request and returns the status and the raw answer. into may be nil.
func (b *box) ask(token, method, path string, body, into any) (int, string) {
	b.Helper()
	var in io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		in = bytes.NewReader(data)
	}
	r, _ := http.NewRequest(method, b.url+"/api/v1"+path, in)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w, err := http.DefaultClient.Do(r)
	if err != nil {
		b.Fatal(err)
	}
	defer w.Body.Close()
	data, _ := io.ReadAll(w.Body)
	if into != nil {
		if err := json.Unmarshal(data, into); err != nil {
			b.Fatalf("%s %s: %v: %s", method, path, err, data)
		}
	}
	return w.StatusCode, string(data)
}

func (b *box) want(status int, token, method, path string, body, into any) string {
	b.Helper()
	got, text := b.ask(token, method, path, body, into)
	if got != status {
		b.Fatalf("%s %s: got %d, want %d: %s", method, path, got, status, text)
	}
	return text
}

func (b *box) owner() string {
	b.Helper()
	var t newToken
	b.want(200, "", "POST", "/pair", map[string]string{"code": stickCode, "device_name": "phone"}, &t)
	return t.Token
}

type object = map[string]any

func TestFromTheStickToAPlayingRecording(t *testing.T) {
	b, cam := newBox(t), testcam.Start(t, "libx264", true)
	owner := b.owner()
	var made struct{ ID string }
	text := b.want(201, owner, "POST", "/cameras", object{"name": "Front door", "username": testcam.Username, "password": testcam.Password,
		"main": object{"url": cam.URL}}, &made)
	if strings.Contains(text, "p@ss") {
		t.Fatal("the answer has the password of the camera", text)
	}
	started := time.Now().UTC()
	var now struct {
		Status model.Status
		Can    map[string]bool
	}
	for !now.Status.Recording || now.Status.State != "online" {
		if time.Since(started) > 20*time.Second {
			t.Fatalf("it does not record: %+v", now)
		}
		time.Sleep(100 * time.Millisecond)
		b.want(200, owner, "GET", "/cameras/"+made.ID, nil, &now)
	}
	if now.Status.Codec != "h264" || now.Status.Width != 640 || now.Status.Height != 360 {
		t.Fatalf("%+v", now.Status)
	}
	var health struct {
		OK      bool
		Version string
	}
	b.want(200, "", "GET", "/health", nil, &health)
	if !health.OK || health.Version != "1.2.3" {
		t.Fatal(health)
	}
	time.Sleep(8 * time.Second)
	if parts, err := b.manager.Segments(t.Context(), made.ID, time.Now().Add(-1500*time.Millisecond), time.Now()); err != nil || len(parts) != 1 {
		t.Fatal("what was recorded a second ago cannot be played yet", err)
	}
	between := "from=" + url.QueryEscape(started.Add(-time.Minute).Format(time.RFC3339)) + "&to=" + url.QueryEscape(time.Now().UTC().Add(time.Minute).Format(time.RFC3339))
	var line []struct {
		CameraID string `json:"camera_id"`
		Recorded []struct{ From, To time.Time }
	}
	b.want(200, owner, "GET", "/timeline?"+between, nil, &line)
	if len(line) != 1 || len(line[0].Recorded) != 1 || line[0].Recorded[0].To.Sub(line[0].Recorded[0].From) < 5*time.Second {
		t.Fatalf("one range without a hole is expected: %+v", line)
	}
	// ffmpeg plays the playlist like a phone does.
	list := b.want(200, owner, "GET", "/cameras/"+made.ID+"/recording/index.m3u8?"+between, nil, nil)
	if !strings.Contains(list, "#EXT-X-MAP") || !strings.HasSuffix(list, "#EXT-X-ENDLIST\n") {
		t.Fatal(list)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-headers", "Authorization: Bearer "+owner+"\r\n", "-allowed_extensions", "ALL", "-extension_picky", "0",
		"-count_frames", "-select_streams", "v", "-show_entries", "stream=nb_read_frames", "-of", "csv=p=0",
		b.url+"/api/v1/cameras/"+made.ID+"/recording/index.m3u8?"+between).CombinedOutput()
	frames := regexp.MustCompile(`\d+`).FindString(string(out))
	if err != nil || len(frames) < 2 || strings.Contains(string(out), "rror") {
		t.Fatalf("the recording does not play: %v %s\n%s", err, out, list)
	}
	t.Logf("%s frames played from %d pieces", frames, strings.Count(list, "#EXTINF"))

	// The camera goes away. The box stays healthy, or an update would be undone.
	cam.Stop()
	for deadline := time.Now().Add(20 * time.Second); now.Status.State != "offline"; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%+v", now)
		}
		b.want(200, owner, "GET", "/cameras/"+made.ID, nil, &now)
	}
	if now.Status.Problem == nil || *now.Status.Problem != "no_route" || now.Status.Recording {
		t.Fatalf("%+v", now.Status)
	}
	b.want(200, "", "GET", "/health", nil, &health)
	if !health.OK {
		t.Fatal("a camera that is offline made the box unhealthy")
	}
	// Deleting it with its recordings leaves no file.
	b.want(204, owner, "DELETE", "/cameras/"+made.ID+"?recordings=true", nil, nil)
	filepath.WalkDir(b.folder, func(path string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			t.Error("still there:", path)
		}
		return nil
	})
}

func TestTheFamilySeesOnlyWhatItMay(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	var one, two, sam struct{ ID string }
	b.want(201, owner, "POST", "/cameras", object{"name": "One", "enabled": false, "username": "secretname", "main": object{"url": "rtsp://192.0.2.7/one"}}, &one)
	b.want(201, owner, "POST", "/cameras", object{"name": "Two", "enabled": false, "main": object{"url": "rtsp://192.0.2.7/two"}}, &two)
	b.want(201, owner, "POST", "/users", object{"username": "sam", "role": "viewer", "camera_ids": []string{one.ID}}, &sam)
	if code := b.want(422, owner, "POST", "/users", object{"username": "SAM", "role": "viewer"}, nil); !strings.Contains(code, "name_taken") {
		t.Fatal(code)
	}
	var invitation struct{ Code, Link string }
	b.want(201, owner, "POST", "/pairing-codes", object{"user_id": sam.ID, "invitation": true}, &invitation)
	var phone newToken
	b.want(200, "", "POST", "/pair", object{"code": invitation.Code, "device_name": "Sam's phone"}, &phone)
	b.want(422, phone.Token, "PUT", "/me/password", object{"password": "short"}, nil)
	b.want(204, phone.Token, "PUT", "/me/password", object{"password": "a long password"}, nil)
	b.want(401, phone.Token, "PUT", "/me/password", object{"current": "wrong", "password": "another password"}, nil)
	var again newToken
	b.want(200, "", "POST", "/login", object{"username": "Sam", "password": "a long password", "device_name": "tablet"}, &again)

	list := b.want(200, again.Token, "GET", "/cameras", nil, nil)
	if !strings.Contains(list, "One") || strings.Contains(list, "Two") || strings.Contains(list, "192.0.2.7") || strings.Contains(list, "secretname") {
		t.Fatal(list)
	}
	b.want(404, again.Token, "GET", "/cameras/"+two.ID, nil, nil)
	b.want(404, again.Token, "GET", "/cameras/"+two.ID+"/recording/index.m3u8?from=2027-01-01T00:00:00Z&to=2027-01-01T01:00:00Z", nil, nil)
	b.want(404, again.Token, "GET", "/cameras/"+two.ID+"/recording/file/1", nil, nil)
	for _, r := range [][2]string{{"PATCH", "/cameras/" + one.ID}, {"POST", "/cameras"}, {"GET", "/users"}, {"GET", "/changes"}, {"GET", "/tokens"}} {
		b.want(403, again.Token, r[0], r[1], object{}, nil)
	}
	b.want(403, again.Token, "POST", "/pairing-codes", object{"user_id": "somebody else"}, nil)
	b.want(204, again.Token, "POST", "/logout", nil, nil)
	b.want(401, again.Token, "GET", "/cameras", nil, nil)
	b.want(204, owner, "DELETE", "/users/"+sam.ID, nil, nil)
	b.want(401, phone.Token, "GET", "/me", nil, nil)
}

// Every address needs a token, except those that are open on purpose.
func TestStrangersGetNothing(t *testing.T) {
	b := newBox(t)
	for _, r := range [][2]string{{"GET", "/me"}, {"GET", "/cameras"}, {"POST", "/cameras"}, {"GET", "/cameras/x"}, {"PATCH", "/cameras/x"}, {"DELETE", "/cameras/x"},
		{"PUT", "/cameras/order"}, {"GET", "/timeline"}, {"GET", "/cameras/x/recording/index.m3u8"}, {"GET", "/cameras/x/recording/file/1"}, {"GET", "/stream"},
		{"GET", "/cameras/x/live/index.m3u8"}, {"POST", "/cameras/x/live/whep"}, {"DELETE", "/cameras/x/live/whep/x"}, {"GET", "/cameras/x/snapshot"},
		{"POST", "/media-token"}, {"GET", "/local"}, {"PUT", "/me/push"}, {"DELETE", "/me/push"}, {"GET", "/settings"}, {"PATCH", "/settings"},
		{"GET", "/users"}, {"POST", "/users"}, {"PATCH", "/users/x"}, {"DELETE", "/users/x"}, {"POST", "/users/x/sign-out"}, {"GET", "/tokens"}, {"POST", "/tokens"}, {"DELETE", "/tokens/x"},
		{"GET", "/changes"}, {"POST", "/changes/1/undo"}, {"POST", "/logout"}, {"PUT", "/me/password"}, {"POST", "/pairing-codes"}} {
		b.want(401, "", r[0], r[1], nil, nil)
		b.want(401, "jiris_wrong", r[0], r[1], nil, nil)
	}
	for range 5 {
		b.want(401, "", "POST", "/pair", object{"code": "AAAA-AAAA-AAAA-AAAA", "device_name": "x"}, nil)
	}
	b.want(429, "", "POST", "/pair", object{"code": stickCode, "device_name": "x"}, nil)
}

func TestAnAgentChangesASettingAndTheOwnerUndoesIt(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	var agent newToken
	b.want(201, owner, "POST", "/tokens", object{"name": "helper", "role": "admin"}, &agent)
	var c struct {
		ID     string
		Name   string
		Record model.RecordSettings
	}
	b.want(201, agent.Token, "POST", "/cameras", object{"name": "Yard", "enabled": false, "password": "hunter22", "main": object{"url": "rtsp://192.0.2.7/one"}}, &c)
	b.want(200, agent.Token, "PATCH", "/cameras/"+c.ID, object{"record": object{"keep_days": 14}}, &c)
	if c.Name != "Yard" || c.Record.Mode != "continuous" || c.Record.KeepDays == nil || *c.Record.KeepDays != 14 {
		t.Fatalf("a small change must keep the rest: %+v", c)
	}
	if text := b.want(422, agent.Token, "PATCH", "/cameras/"+c.ID, object{"recrod": object{}}, nil); !strings.Contains(text, "recrod") {
		t.Fatal("a misspelled setting must be named", text)
	}
	var history struct {
		Changes []struct {
			ID, By, Operation string
			ByAgent           bool `json:"by_agent"`
		}
	}
	text := b.want(200, owner, "GET", "/changes", nil, &history)
	if strings.Contains(text, "hunter22") || strings.Contains(text, "argon2id") {
		t.Fatal("the history has a secret", text)
	}
	last := history.Changes[0]
	if last.By != "helper" || !last.ByAgent || last.Operation != "updateCamera" {
		t.Fatalf("%+v", last)
	}
	b.want(204, owner, "POST", "/changes/"+last.ID+"/undo", nil, nil)
	c.Record.KeepDays = nil
	b.want(200, owner, "GET", "/cameras/"+c.ID, nil, &c)
	if c.Record.KeepDays != nil {
		t.Fatal("not undone")
	}
	var kept model.Camera
	if err := b.db.Get(t.Context(), store.Cameras, c.ID, &kept); err != nil || kept.Password != "hunter22" {
		t.Fatal("undo lost the password", err)
	}
	b.want(409, owner, "DELETE", "/users/"+ownerID(b, owner), nil, nil)
}

func ownerID(b *box, token string) string {
	var me struct{ ID string }
	b.want(200, token, "GET", "/me", nil, &me)
	return me.ID
}

func TestPhonesAtHomeNeedHTTPS(t *testing.T) {
	b := newBox(t)
	pair, fingerprint, err := Certificate(t.Context(), b.db)
	if err != nil {
		t.Fatal(err)
	}
	if again, same, err := Certificate(t.Context(), b.db); err != nil || same != fingerprint || !bytes.Equal(again.Certificate[0], pair.Certificate[0]) {
		t.Fatal("a restart changed the certificate", err)
	}
	friend := tailnet[0].Addr().Next().String()
	for from, want := range map[string]bool{"127.0.0.1:5": true, "[::1]:5": true, friend + ":5": true, "[fd7a:115c:a1e0::1]:5": true, "[::ffff:" + friend + "]:5": true,
		"192.0.2.20:5": false, "[fe80::1]:5": false, "203.0.113.4:5": false, "": false} {
		if got := protected(&http.Request{RemoteAddr: from}); got != want {
			t.Error(from, got)
		}
	}
	// The header of Cloudflare counts only on the socket of the tunnel.
	r := &http.Request{RemoteAddr: "192.0.2.20:5", Header: http.Header{"Cf-Connecting-Ip": {"198.51.100.1"}}}
	if address(r) != "192.0.2.20" || address(r.WithContext(context.WithValue(t.Context(), tunnelKey{}, true))) != "tunnel 198.51.100.1" {
		t.Fatal(address(r))
	}
}

func TestAPhoneThatSignsOutGetsNoNotifications(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	device := strings.Repeat("0a", 32)
	b.want(422, owner, "PUT", "/me/push", object{"kind": "apns", "token": "../../3/device"}, nil)
	b.want(204, owner, "PUT", "/me/push", object{"kind": "apns", "token": device, "environment": "development"}, nil)
	if list, err := b.db.PushTargets(t.Context()); err != nil || len(list) != 1 || list[0].Address != device || list[0].Environment != "development" {
		t.Fatal(list, err)
	}
	b.want(204, owner, "POST", "/logout", nil, nil)
	if list, _ := b.db.PushTargets(t.Context()); len(list) != 0 {
		t.Fatal(list)
	}
}
