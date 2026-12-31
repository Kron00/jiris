package api

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

func TestANewPasswordSignsOtherPhonesOut(t *testing.T) {
	b := newBox(t)
	mine := b.owner()
	var code struct{ Code string }
	var lost, agent newToken
	b.want(204, mine, "PUT", "/me/password", object{"password": "the old password"}, nil)
	b.want(200, "", "POST", "/login", object{"username": "owner", "password": "the old password", "device_name": "lost phone"}, &lost)
	b.want(201, mine, "POST", "/tokens", object{"name": "helper", "role": "viewer", "password": "the old password"}, &agent)
	b.want(201, lost.Token, "POST", "/pairing-codes", object{"invitation": true}, &code)
	b.want(204, mine, "PUT", "/me/password", object{"current": "the old password", "password": "the new password"}, nil)
	b.want(401, lost.Token, "GET", "/me", nil, nil)
	b.want(401, "", "POST", "/pair", object{"code": code.Code, "device_name": "thief"}, nil)
	b.want(200, mine, "GET", "/me", nil, nil)
	b.want(200, agent.Token, "GET", "/me", nil, nil)
}

// When the disk is full the oldest recordings go, so exports must not fill it.
func TestExportsCannotPushOutRecordings(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	var cam struct{ ID string }
	b.want(201, owner, "POST", "/cameras", object{"name": "Yard", "enabled": false, "main": object{"url": "rtsp://192.0.2.1/1"}}, &cam)
	size, err := b.manager.Size()
	if err != nil {
		t.Fatal(err)
	}
	old := model.Export{ID: store.NewID(), Name: "old", CameraID: cam.ID, State: "ready", Bytes: size / 4, CreatedAt: time.Now()}
	if err := b.db.SaveExport(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	in := object{"camera_id": cam.ID, "from": time.Now().Add(-time.Hour), "to": time.Now()}
	if text := b.want(409, owner, "POST", "/exports", in, nil); !strings.Contains(text, "exports_full") {
		t.Fatal(text)
	}
	b.want(204, owner, "DELETE", "/exports/"+old.ID, nil, nil)
	b.want(202, owner, "POST", "/exports", in, nil)
}

func TestAnOpenStreamFollowsTheRights(t *testing.T) {
	b := newBox(t)
	b.server.Events.Beat = 50 * time.Millisecond
	owner := b.owner()
	var user struct{ ID string }
	var code struct{ Code string }
	var viewer newToken
	b.want(201, owner, "POST", "/users", object{"username": "sam", "camera_ids": []string{"yard", "door"}}, &user)
	b.want(201, owner, "POST", "/pairing-codes", object{"user_id": user.ID}, &code)
	b.want(200, "", "POST", "/pair", object{"code": code.Code, "device_name": "phone"}, &viewer)
	r, _ := http.NewRequest("GET", b.url+"/api/v1/stream", nil)
	r.Header.Set("Authorization", "Bearer "+viewer.Token)
	w, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Body.Close()
	lines := bufio.NewScanner(w.Body)
	until := func(text string) (seen string) {
		for lines.Scan() {
			seen += lines.Text() + "\n"
			if strings.Contains(lines.Text(), text) {
				return seen
			}
		}
		return seen + "(the end)"
	}
	until("hello")
	b.server.Events.Send("camera.status", "yard", "yard 1")
	if got := until("yard 1"); strings.Contains(got, "(the end)") {
		t.Fatal(got)
	}
	b.want(200, owner, "PATCH", "/users/"+user.ID, object{"camera_ids": []string{"door"}}, nil)
	time.Sleep(200 * time.Millisecond)
	b.server.Events.Send("camera.status", "yard", "yard 2")
	b.server.Events.Send("camera.status", "door", "door 1")
	if got := until("door 1"); strings.Contains(got, "yard 2") || strings.Contains(got, "(the end)") {
		t.Fatal(got)
	}
	b.want(204, owner, "DELETE", "/users/"+user.ID, nil, nil)
	if got := until("never"); !strings.Contains(got, "(the end)") {
		t.Fatal(got)
	}
}
