package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/model"
)

// away asks as somebody on the internet does, through the tunnel.
func (b *box) away(from, token, method, path string, body any) (int, string) {
	b.Helper()
	data, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(data))
	r.Header.Set("CF-Connecting-IP", from)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	b.server.Handler().ServeHTTP(w, r.WithContext(context.WithValue(b.Context(), tunnelKey{}, true)))
	text, _ := io.ReadAll(w.Body)
	return w.Code, string(text)
}

func TestTheInternetGetsLessThanTheHome(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	var agent newToken
	b.want(201, owner, "POST", "/tokens", object{"name": "helper", "role": "admin"}, &agent)
	b.want(200, agent.Token, "GET", "/me", nil, nil)
	if code, text := b.away("198.51.100.1", agent.Token, "GET", "/me", nil); code != 403 || !strings.Contains(text, "use_tailscale") {
		t.Fatal("the token of an agent works from the internet", code, text)
	}
	if code, text := b.away("198.51.100.1", owner, "GET", "/me", nil); code != 200 {
		t.Fatal("a phone does not work from the internet", code, text)
	}
	var media struct{ Token string }
	b.want(200, agent.Token, "POST", "/media-token", nil, &media)
	if code, _ := b.away("198.51.100.1", "", "GET", "/cameras/x/live/index.m3u8?access_token="+media.Token, nil); code != 403 {
		t.Fatal("the media token of an agent works from the internet", code)
	}
	if text := b.want(200, "", "GET", "/health", nil, nil); !strings.Contains(text, "1.2.3") {
		t.Fatal(text)
	}
	if code, text := b.away("198.51.100.1", "", "GET", "/health", nil); code != 200 || strings.TrimSpace(text) != `{"ok":true}` {
		t.Fatal("a stranger learns more than that the box is there", code, text)
	}
}

// Apple asks for this from the internet, and only then do password managers fill in the login of the app.
func TestAppleLearnsWhichAppBelongsToTheAddress(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	apple := func() (int, string, string) {
		r := httptest.NewRequest("GET", "/.well-known/apple-app-site-association", nil)
		w := httptest.NewRecorder()
		b.server.Handler().ServeHTTP(w, r.WithContext(context.WithValue(b.Context(), tunnelKey{}, true)))
		return w.Code, w.Header().Get("Content-Type"), strings.TrimSpace(w.Body.String())
	}
	if code, _, text := apple(); code != 404 {
		t.Fatal("a box without an app names one", code, text)
	}
	b.want(200, owner, "PATCH", "/settings", object{"push": object{"key_id": "KEY1234567", "team_id": "TEAM123456", "topic": "com.example.jiris", "key": "-----BEGIN TEST-----\nAAAA\n-----END TEST-----\n"}}, nil)
	if code, kind, text := apple(); code != 200 || kind != "application/json" || text != `{"webcredentials":{"apps":["TEAM123456.com.example.jiris"]}}` {
		t.Fatal(code, kind, text)
	}
}

func TestALostPhoneCannotComeBack(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	me := ownerID(b, owner)
	var kid struct{ ID string }
	var tokens []struct {
		ID, Name string
		UserID   string `json:"user_id"`
		Agent    bool
	}
	b.want(201, owner, "POST", "/users", object{"username": "kid", "role": "viewer"}, &kid)
	code := func(token string, in object) string {
		var made struct{ Code string }
		b.want(201, token, "POST", "/pairing-codes", in, &made)
		return made.Code
	}
	lose := func(name string) newToken {
		var phone newToken
		b.want(200, "", "POST", "/pair", object{"code": code(owner, object{}), "device_name": name}, &phone)
		return phone
	}
	works := func(status int, codes ...string) {
		t.Helper()
		for _, c := range codes {
			b.want(status, "", "POST", "/pair", object{"code": c, "device_name": "thief"}, nil)
		}
	}

	// The owner ends one phone in the list.
	lost := lose("lost")
	b.want(200, owner, "GET", "/tokens", nil, &tokens)
	id := ""
	for _, one := range tokens {
		if one.Name == "lost" && one.UserID == me && !one.Agent {
			id = one.ID
		}
	}
	own, other := code(lost.Token, object{"invitation": true}), code(lost.Token, object{"invitation": true, "user_id": kid.ID})
	fine := code(owner, object{"invitation": true, "user_id": kid.ID})
	b.want(204, owner, "DELETE", "/tokens/"+id, nil, nil)
	b.want(401, lost.Token, "GET", "/me", nil, nil)
	works(401, own, other)
	works(200, fine)

	// The owner ends everything at once.
	b.want(204, owner, "PUT", "/me/password", object{"password": "the old password"}, nil)
	lost = lose("lost again")
	var agent newToken
	b.want(201, lost.Token, "POST", "/tokens", object{"name": "back door", "role": "admin", "password": "the old password"}, &agent)
	own, other = code(agent.Token, object{"invitation": true}), code(agent.Token, object{"invitation": true, "user_id": kid.ID})
	b.want(204, owner, "POST", "/users/"+me+"/sign-out", nil, nil)
	b.want(200, owner, "GET", "/me", nil, nil)
	b.want(401, lost.Token, "GET", "/me", nil, nil)
	b.want(401, agent.Token, "GET", "/me", nil, nil)
	b.want(401, "", "POST", "/login", object{"username": "owner", "password": "the old password", "device_name": "thief"}, nil)
	works(401, own, other)
	b.want(204, owner, "PUT", "/me/password", object{"password": "a new password"}, nil)
	b.want(404, owner, "POST", "/users/nobody/sign-out", nil, nil)
}

// The token of an agent never ends, so a phone that somebody found must not be enough to make one.
func TestATokenForAnAgentNeedsThePassword(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	b.want(204, owner, "PUT", "/me/password", object{"password": "correct horse"}, nil)
	if text := b.want(422, owner, "POST", "/tokens", object{"name": "x", "role": "viewer"}, nil); !strings.Contains(text, "password_needed") {
		t.Fatal(text)
	}
	b.want(201, owner, "POST", "/tokens", object{"name": "x", "role": "viewer", "password": "correct horse"}, nil)

	// The one with the phone has very many addresses.
	checked := 0
	for i := range 60 {
		code, text := b.away(fmt.Sprintf("198.51.100.%d", i), owner, "POST", "/tokens", object{"name": "x", "role": "viewer", "password": "wrong"})
		switch code {
		case 401:
			checked++
		case 429:
		default:
			t.Fatal(code, text)
		}
		if code, _ := b.away(fmt.Sprintf("203.0.113.%d", i), owner, "PUT", "/me/password", object{"current": "wrong", "password": "my own password"}); code == 401 {
			checked++
		}
	}
	if checked > 6 {
		t.Fatal("passwords checked:", checked)
	}
}

// A notification goes through Apple, so its token opens one picture for an hour.
func TestTheTokenOfANotificationOpensOnePicture(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	door := b.offline(owner, "Door")
	one, two := b.event(door, "person", time.Now()), b.event(door, "person", time.Now())
	for _, e := range []model.Event{one, two} {
		os.WriteFile(b.server.Watcher.Picture(e.ID), []byte("jpeg"), 0o600)
	}
	session, err := b.server.Access.Check(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	token, err := b.server.Access.PictureToken(t.Context(), session, one.ID)
	if err != nil {
		t.Fatal(err)
	}
	b.want(200, "", "GET", "/events/"+one.ID+"/thumbnail?access_token="+token, nil, nil)
	for _, path := range []string{"/events/" + two.ID + "/thumbnail", "/cameras/" + door + "/live/index.m3u8", "/cameras/" + one.ID + "/live/index.m3u8", "/cameras/" + door + "/recording/file/1"} {
		b.want(401, "", "GET", path+"?access_token="+token, nil, nil)
	}
	// Nobody can turn it into one for everything.
	parts := strings.Split(token, ".")
	b.want(401, "", "GET", "/events/"+one.ID+"/thumbnail?access_token="+parts[0]+"."+parts[1]+"."+parts[3], nil, nil)
}

// The answer is made in memory, so a long list of the same camera must not make it huge.
func TestATimelineHasEachCameraOnce(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	door, yard := b.offline(owner, "Door"), b.offline(owner, "Yard")
	between := "?from=2027-01-01T00:00:00Z&to=2027-01-01T01:00:00Z"
	var line []object
	b.want(200, owner, "GET", "/timeline"+between+strings.Repeat("&camera="+door, 1000)+"&camera=nobody", nil, &line)
	if len(line) != 1 {
		t.Fatal(len(line))
	}
	b.want(200, owner, "GET", "/timeline"+between, nil, &line)
	if len(line) != 2 {
		t.Fatal(len(line), yard)
	}
	b.want(200, owner, "GET", "/timeline"+between+"&camera=nobody", nil, &line)
	if len(line) != 0 {
		t.Fatal(line)
	}
}
