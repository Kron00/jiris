package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	"github.com/Kron00/jiris/internal/testcam"
)

// offline adds a camera that nobody can reach.
func (b *box) offline(owner, name string) string {
	b.Helper()
	var made struct{ ID string }
	b.want(201, owner, "POST", "/cameras", object{"name": name, "main": object{"url": "rtsp://127.0.0.1:1/x"}}, &made)
	return made.ID
}

func (b *box) event(cameraID, label string, at time.Time, zones ...string) model.Event {
	b.Helper()
	end := at.Add(5 * time.Second)
	e := model.Event{ID: store.NewID(), CameraID: cameraID, Label: label, Score: 0.9, StartedAt: at.UTC().Truncate(time.Millisecond), EndedAt: &end, Zones: append([]string{}, zones...)}
	if err := b.db.SaveEvent(b.Context(), e); err != nil {
		b.Fatal(err)
	}
	return e
}

func TestEvents(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	door, yard := b.offline(owner, "Door"), b.offline(owner, "Yard")
	start := time.Now().Add(-time.Hour)
	for i := range 7 {
		b.event(door, "person", start.Add(time.Duration(i)*time.Minute), "Path")
	}
	car := b.event(yard, "car", start.Add(30*time.Second))

	type page struct {
		Events []model.Event
		Next   *string
	}
	var got page
	seen := map[string]bool{}
	for path := "/events?limit=3"; ; path = "/events?limit=3&cursor=" + *got.Next {
		got = page{}
		b.want(200, owner, "GET", path, nil, &got)
		for i, e := range got.Events {
			if seen[e.ID] || i > 0 && e.StartedAt.After(got.Events[i-1].StartedAt) {
				t.Fatal("twice, or in the wrong order", e)
			}
			seen[e.ID] = true
		}
		if got.Next == nil {
			break
		}
	}
	if len(seen) != 8 {
		t.Fatal(len(seen))
	}
	for query, want := range map[string]int{"camera=" + yard: 1, "label=person": 7, "label=person&label=car": 8, "zone=Path": 7, "zone=X": 0, "starred=true": 0, "reviewed=false": 8,
		"from=" + start.Add(6*time.Minute).UTC().Format(time.RFC3339): 1} {
		got = page{}
		if b.want(200, owner, "GET", "/events?"+query, nil, &got); len(got.Events) != want {
			t.Errorf("%s: %d events, want %d", query, len(got.Events), want)
		}
	}
	b.want(422, owner, "GET", "/events?limit=1000", nil, nil)
	b.want(422, owner, "GET", "/events?starred=maybe", nil, nil)

	var e model.Event
	b.want(200, owner, "PATCH", "/events/"+car.ID, object{"starred": true, "note": "Mail"}, &e)
	if !e.Starred || e.Note != "Mail" || e.Reviewed {
		t.Fatal(e)
	}
	// What a person wrote stays when the watcher saves the event again.
	b.db.SaveEvent(t.Context(), car)
	if b.want(200, owner, "GET", "/events/"+car.ID, nil, &e); !e.Starred || e.Note != "Mail" {
		t.Fatal(e)
	}

	// The picture opens with a media token, because a notification and an image view cannot send a header.
	os.WriteFile(b.server.Watcher.Picture(car.ID), []byte("jpeg"), 0o600)
	var media struct{ Token string }
	b.want(200, owner, "POST", "/media-token", nil, &media)
	if text := b.want(200, "", "GET", "/events/"+car.ID+"/thumbnail?access_token="+media.Token, nil, nil); text != "jpeg" {
		t.Fatal(text)
	}
	// The box is in the file, so that it belongs to this picture.
	for file, box := range map[string]string{"jpeg": "", "\xff\xd8\xff\xfe\x00\x21jiris-box 0.5,0.25,0.125,0.0625\xff\xd9": "0.5,0.25,0.125,0.0625"} {
		os.WriteFile(b.server.Watcher.Picture(car.ID), []byte(file), 0o600)
		got, err := http.Get(b.url + "/api/v1/events/" + car.ID + "/thumbnail?access_token=" + media.Token)
		if err != nil {
			t.Fatal(err)
		}
		got.Body.Close()
		if got.Header.Get("Jiris-Box") != box {
			t.Fatalf("%q", got.Header)
		}
	}
	b.want(401, "", "GET", "/events/"+car.ID+"?access_token="+media.Token, nil, nil)
	b.want(401, "", "GET", "/events?access_token="+media.Token, nil, nil)

	// Somebody who may see only one camera.
	var kid struct{ ID string }
	b.want(201, owner, "POST", "/users", object{"username": "kid", "role": "viewer", "camera_ids": []string{door}}, &kid)
	var code struct{ Code string }
	b.want(201, owner, "POST", "/pairing-codes", object{"user_id": kid.ID}, &code)
	var viewer newToken
	b.want(200, "", "POST", "/pair", object{"code": code.Code}, &viewer)
	got = page{}
	if b.want(200, viewer.Token, "GET", "/events?limit=200", nil, &got); len(got.Events) != 7 {
		t.Fatal(len(got.Events))
	}
	got = page{}
	if b.want(200, viewer.Token, "GET", "/events?camera="+yard, nil, &got); len(got.Events) != 0 {
		t.Fatal(got.Events)
	}
	for _, path := range []string{"/events/" + car.ID, "/events/" + car.ID + "/thumbnail"} {
		b.want(404, viewer.Token, "GET", path, nil, nil)
	}
	b.want(404, viewer.Token, "PATCH", "/events/"+car.ID, object{"starred": false}, nil)
	b.want(403, viewer.Token, "DELETE", "/events/"+car.ID, nil, nil)
	for _, path := range []string{"/alert-rules", "/system", "/settings", "/detection", "/detectors", "/update", "/users", "/changes"} {
		b.want(403, viewer.Token, "GET", path, nil, nil)
	}
	b.want(422, viewer.Token, "POST", "/exports", object{"camera_id": yard, "from": start, "to": start.Add(time.Minute)}, nil)

	var line []struct {
		CameraID string `json:"camera_id"`
		Events   []struct{ ID, Label string }
	}
	between := "from=" + start.Add(-time.Minute).UTC().Format(time.RFC3339) + "&to=" + time.Now().UTC().Format(time.RFC3339)
	if b.want(200, viewer.Token, "GET", "/timeline?"+between, nil, &line); len(line) != 1 || len(line[0].Events) != 7 {
		t.Fatal(line)
	}

	b.want(204, owner, "DELETE", "/events/"+car.ID, nil, nil)
	b.want(404, owner, "GET", "/events/"+car.ID, nil, nil)
	if _, err := os.Stat(b.server.Watcher.Picture(car.ID)); err == nil {
		t.Error("the picture is still there")
	}
}

func TestProfilesChangeCameras(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	id := b.offline(owner, "Living room")
	var home, away struct {
		ID     string
		Active bool
	}
	b.want(201, owner, "POST", "/profiles", object{"name": "Home", "camera_overrides": object{id: object{"enabled": false}}}, &home)
	b.want(201, owner, "POST", "/profiles", object{"name": "Away"}, &away)
	b.want(422, owner, "POST", "/profiles", object{"name": "X", "camera_overrides": object{id: object{"password": "x"}}}, nil)
	b.want(422, owner, "POST", "/profiles", object{"name": "X", "schedule": []object{{"days": []string{"mo"}, "from": "1", "to": "2"}}}, nil)

	b.want(204, owner, "POST", "/profiles/"+home.ID+"/activate", nil, nil)
	if s := b.manager.Status(id); s.State != "disabled" {
		t.Fatal("the camera films at home", s)
	}
	var list []struct {
		ID     string
		Active bool
	}
	if b.want(200, owner, "GET", "/profiles", nil, &list); !list[0].Active || list[1].Active {
		t.Fatal(list)
	}
	b.want(204, owner, "POST", "/profiles/"+away.ID+"/activate", object{"until": time.Now().Add(time.Hour)}, nil)
	if s := b.manager.Status(id); s.State == "disabled" {
		t.Fatal("the camera is off", s)
	}
	b.want(422, owner, "POST", "/profiles/"+away.ID+"/activate", object{"until": time.Now().Add(-time.Hour)}, nil)
	b.want(404, owner, "POST", "/profiles/x/activate", nil, nil)
	// A schedule for the whole week takes over when somebody deletes the active profile.
	week := []object{{"days": []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, "from": "00:00", "to": "00:00"}}
	b.want(200, owner, "PATCH", "/profiles/"+home.ID, object{"schedule": week}, nil)
	b.want(204, owner, "DELETE", "/profiles/"+away.ID, nil, nil)
	if s := b.manager.Status(id); s.State != "disabled" || b.server.Profile() != home.ID {
		t.Fatal(s, b.server.Profile())
	}
	// Undo works for them too.
	var history struct {
		Changes []struct{ ID, Operation string }
	}
	b.want(200, owner, "GET", "/changes", nil, &history)
	if history.Changes[0].Operation != "deleteProfile" {
		t.Fatal(history.Changes[0])
	}
	b.want(204, owner, "POST", "/changes/"+history.Changes[0].ID+"/undo", nil, nil)
	list = nil
	if b.want(200, owner, "GET", "/profiles", nil, &list); len(list) != 2 {
		t.Fatal(list)
	}
}

func TestAlertRules(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	door := b.offline(owner, "Front door")
	heard := make(chan string, 5)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got struct {
			Camera string `json:"camera"`
			Label  string `json:"label"`
		}
		json.NewDecoder(r.Body).Decode(&got)
		heard <- r.Method + " " + got.Camera + " " + got.Label
	}))
	defer other.Close()
	var rule model.AlertRule
	b.want(201, owner, "POST", "/alert-rules", object{"name": "Cars", "labels": []string{"car"}, "camera_ids": []string{door}, "actions": []object{{"kind": "webhook", "url": other.URL}}}, &rule)
	if rule.CooldownSeconds != 60 || !rule.Enabled || rule.Actions[0].Method != "POST" {
		t.Fatalf("%+v", rule)
	}
	var results []struct {
		Action, Problem string
		OK              bool
	}
	b.want(200, owner, "POST", "/alert-rules/"+rule.ID+"/test", nil, &results)
	if len(results) != 1 || !results[0].OK || <-heard != "POST Front door car" {
		t.Fatal(results)
	}
	for _, wrong := range []object{{"kind": "x"}, {"kind": "webhook", "url": "file:///etc/passwd"}, {"kind": "email", "to": []string{"a@example.com\r\nBcc: b@example.com"}}, {"kind": "email"}} {
		b.want(422, owner, "PATCH", "/alert-rules/"+rule.ID, object{"actions": []object{wrong}}, nil)
	}
	var after model.AlertRule // a new one: json would keep parts of the old list here in the test
	b.want(200, owner, "PATCH", "/alert-rules/"+rule.ID, object{"actions": []object{{"kind": "push"}}}, &after)
	if after.Actions[0].URL != "" || after.Name != "Cars" {
		t.Error("a part of the old action is still there", after)
	}
	b.want(204, owner, "DELETE", "/alert-rules/"+rule.ID, nil, nil)
}

func TestFirstStart(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	path := filepath.Join(t.TempDir(), "initial-settings.json")
	os.WriteFile(path, []byte(`{"name":"House","timezone":"America/Denver","remote":{"enabled":false,"address":"jiris.example.com","tunnel_token":"`+strings.Repeat("a", 60)+`"},
		"cameras":[{"id":"door","name":"Door","username":"u","password":"p","main":{"url":"rtsp://127.0.0.1:1/x"},"record":{"mode":"events"}}],
		"profiles":[{"id":"away","name":"Away","camera_overrides":{"door":{"record":{"mode":"continuous"}}}}],
		"alert_rules":[{"name":"All","profile_ids":["away"],"actions":[{"kind":"push"}]}],
		"detection":{"order":["cpu"]}}`), 0o600)
	if err := b.server.First(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the file with the passwords is still there")
	}
	var settings model.Settings
	if b.want(200, owner, "GET", "/settings", nil, &settings); settings.Name != "House" || settings.Timezone != "America/Denver" || settings.Remote.Address != "jiris.example.com" || settings.Remote.TunnelToken != "" {
		t.Fatalf("%+v", settings)
	}
	var cameras []model.Camera
	if b.want(200, owner, "GET", "/cameras", nil, &cameras); len(cameras) != 1 || cameras[0].ID != "door" || cameras[0].Record.Mode != "events" {
		t.Fatal(cameras)
	}
	var rules []model.AlertRule
	if b.want(200, owner, "GET", "/alert-rules", nil, &rules); len(rules) != 1 || rules[0].Name != "All" {
		t.Fatal(rules)
	}
	var detection model.DetectionSettings
	if b.want(200, owner, "GET", "/detection", nil, &detection); fmt.Sprint(detection.Order) != "[cpu]" {
		t.Fatal(detection)
	}
	// The next start changes nothing, also when the owner deleted the rule.
	b.want(204, owner, "DELETE", "/alert-rules/"+rules[0].ID, nil, nil)
	if err := b.server.First(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if b.want(200, owner, "GET", "/alert-rules", nil, &rules); len(rules) != 0 {
		t.Fatal(rules)
	}

	// A new box with a wrong file works, and has the usual alert.
	b = newBox(t)
	owner = b.owner()
	os.WriteFile(path, []byte(`{"name":"House","cameras":[{"name":"x"}]}`), 0o600)
	if err := b.server.First(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if b.want(200, owner, "GET", "/alert-rules", nil, &rules); len(rules) != 2 || rules[0].Name != PeopleRule || rules[1].Name != HealthRule || !slices.Contains(rules[1].Labels, "camera_offline") {
		t.Fatal(rules)
	}
	if b.want(200, owner, "GET", "/settings", nil, &settings); settings.Name != "test" {
		t.Error("half of a wrong file was taken")
	}
}

func TestSystemAndUpdate(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	b.offline(owner, "Door")
	time.Sleep(300 * time.Millisecond)
	var system struct {
		Version string
		Disks   []struct {
			TotalGB float64 `json:"total_gb"`
		}
		Problems []struct{ Code string }
		Restart  *time.Time `json:"restart_needed_since"`
	}
	RestartNeeded = filepath.Join(t.TempDir(), "reboot-required")
	b.want(200, owner, "GET", "/system", nil, &system)
	if system.Restart != nil {
		t.Error("nothing needs a restart", system.Restart)
	}
	os.WriteFile(RestartNeeded, nil, 0o600)
	os.Chtimes(RestartNeeded, time.Time{}, time.Now().Add(24*time.Hour)) // the next update writes into it again
	b.want(200, owner, "GET", "/system", nil, &system)
	if system.Restart == nil || time.Since(*system.Restart).Abs() > time.Minute {
		t.Error("no restart needed", system.Restart)
	}
	var settings model.Settings
	b.want(200, owner, "GET", "/settings", nil, &settings)
	if settings.Updates.Restart != "off" {
		t.Error("the PC restarts without a yes of the owner")
	}
	b.want(422, owner, "PATCH", "/settings", object{"updates": object{"restart": "now"}}, nil)
	b.want(200, owner, "PATCH", "/settings", object{"updates": object{"restart": "automatic"}}, &settings)
	if u := settings.Updates; u != (model.UpdateSettings{Mode: "automatic", FromHour: 3, ToHour: 5, Restart: "automatic"}) {
		t.Errorf("%+v", u)
	}
	if system.Version != "1.2.3" || len(system.Disks) == 0 || system.Disks[0].TotalGB < 1 || len(system.Problems) != 2 {
		t.Fatalf("%+v", system)
	}
	b.want(422, owner, "POST", "/update", object{"action": "rm -rf"}, nil)
	b.want(202, owner, "POST", "/update", object{"action": "install"}, nil)
	if text, _ := os.ReadFile(filepath.Join(b.server.Data, "update-request")); string(text) != "now" {
		t.Fatal(string(text))
	}
	UpdateState = filepath.Join(t.TempDir(), "update.json")
	os.WriteFile(UpdateState, []byte(`{"checked":1798700000.5,"newest":"1.3.0","notes":"New","previous":"1.2.2","bad":{"1.2.9":"no health"}}`), 0o600)
	var update struct {
		Version, Newest, State string
		CanRollBack            bool `json:"can_roll_back"`
		Skipped                map[string]string
	}
	b.want(200, owner, "GET", "/update", nil, &update)
	if update.Version != "1.2.3" || update.Newest != "1.3.0" || !update.CanRollBack || update.Skipped["1.2.9"] == "" || update.State != "checking" {
		t.Fatalf("%+v", update)
	}
	b.want(200, owner, "PATCH", "/detection", object{"order": []string{"cpu", "coral_usb"}}, nil)
	b.want(422, owner, "PATCH", "/detection", object{"order": []string{"gpu"}}, nil)
	b.want(422, owner, "PATCH", "/detection", object{"model": "../../x"}, nil)
}

func TestProbe(t *testing.T) {
	b, cam := newBox(t), testcam.Start(t, "libx264", false)
	owner := b.owner()
	var found struct {
		Streams []struct {
			URL, Codec, Suggested string
			Width                 int
		}
	}
	b.want(200, owner, "POST", "/cameras/probe", object{"address": cam.URL, "username": testcam.Username, "password": testcam.Password}, &found)
	if len(found.Streams) != 1 || found.Streams[0].Codec != "h264" || found.Streams[0].Width != 640 || found.Streams[0].Suggested != "main" {
		t.Fatal(found)
	}
	for _, c := range []struct{ address, password, code string }{{cam.URL, "wrong", "login_failed"}, {"rtsp://127.0.0.1:1/x", "", "no_route"}, {"127.0.0.1:1", "", "no_route"}, {"file:///etc/passwd", "", "bad_stream"}} {
		if text := b.want(422, owner, "POST", "/cameras/probe", object{"address": c.address, "username": testcam.Username, "password": c.password}, nil); !strings.Contains(text, c.code) {
			t.Error(c.address, text)
		}
	}
}
