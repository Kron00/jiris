package api

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/direct"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	"github.com/Kron00/jiris/internal/testcam"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func unixClient(path string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", path)
			},
		},
	}
}

func startUnixSockets(t *testing.T, handler http.Handler) (local, display, tunnel string) {
	t.Helper()
	folder, err := os.MkdirTemp("", "jiris-disp-") // short path for AF_UNIX limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(folder) })
	local = filepath.Join(folder, "local.sock")
	display = filepath.Join(folder, "display.sock")
	tunnel = filepath.Join(folder, "tunnel.sock")

	web := &http.Server{Handler: handler, ConnContext: Entrance(local, display)}
	var listeners []net.Listener
	for _, path := range []string{local, display, tunnel} {
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, ln)
		go web.Serve(ln)
	}
	t.Cleanup(func() {
		web.Close()
		for _, ln := range listeners {
			ln.Close()
		}
	})
	return local, display, tunnel
}

func TestDisplaySettingsValidationDefaultsAndRollback(t *testing.T) {
	b := newBox(t)
	owner := b.owner()

	// Default on a fresh box is "off".
	var settings model.Settings
	b.want(200, owner, "GET", "/settings", nil, &settings)
	if settings.Display.Mode != "off" {
		t.Fatalf("default display.mode = %q, want off", settings.Display.Mode)
	}

	// Valid modes work and persist.
	for _, mode := range []string{"wake", "always", "off"} {
		b.want(200, owner, "PATCH", "/settings", object{"display": object{"mode": mode}}, &settings)
		if settings.Display.Mode != mode {
			t.Fatalf("PATCH display.mode=%q: got %q", mode, settings.Display.Mode)
		}
		var reread model.Settings
		b.want(200, owner, "GET", "/settings", nil, &reread)
		if reread.Display.Mode != mode {
			t.Fatalf("GET after PATCH display.mode=%q: got %q", mode, reread.Display.Mode)
		}
	}

	// Empty mode defaults to "off".
	b.want(200, owner, "PATCH", "/settings", object{"display": object{"mode": "wake"}}, &settings)
	b.want(200, owner, "PATCH", "/settings", object{"display": object{"mode": ""}}, &settings)
	if settings.Display.Mode != "off" {
		t.Fatalf("empty display.mode got %q, want off", settings.Display.Mode)
	}

	// Invalid modes and unknown fields fail with 422.
	for _, bad := range []object{
		{"display": object{"mode": "on"}},
		{"display": object{"mode": "auto"}},
		{"display": object{"mode": "WAKE"}},
		{"display": object{"mode": "invalid"}},
		{"display": object{"mode": 123}},
		{"display": object{"mode": "wake", "timeout": 60}},
	} {
		b.want(422, owner, "PATCH", "/settings", bad, nil)
	}

	// Legacy v0.1.6 settings JSON (without "display") decodes cleanly as mode "off".
	legacyJSON := json.RawMessage(`{"name":"Legacy","timezone":"UTC","storage":{"keep_free_percent":5},"updates":{"mode":"automatic","from_hour":3,"to_hour":5,"restart":"off"},"remote":{"enabled":false,"address":"","stun":"stun:stun.cloudflare.com:3478"}}`)
	if err := b.db.Edit(t.Context(), store.Actor{Name: "test"}, "legacy", store.Settings, boxID, func(json.RawMessage) (any, error) {
		return legacyJSON, nil
	}); err != nil {
		t.Fatal(err)
	}
	var fromLegacy model.Settings
	b.want(200, owner, "GET", "/settings", nil, &fromLegacy)
	if fromLegacy.Name != "Legacy" || fromLegacy.Display.Mode != "off" {
		t.Fatalf("legacy decode: %+v", fromLegacy)
	}

	// Rollback compatibility: settings JSON saved with display.mode="wake" decodes cleanly
	// into a v0.1.6-shaped Settings struct (which has no Display field).
	b.want(200, owner, "PATCH", "/settings", object{"display": object{"mode": "wake"}}, nil)
	var v016Settings struct {
		Name     string                `json:"name"`
		Timezone string                `json:"timezone"`
		Storage  model.StorageSettings `json:"storage"`
		Updates  model.UpdateSettings  `json:"updates"`
		Remote   model.RemoteSettings  `json:"remote"`
	}
	if err := b.db.Get(t.Context(), store.Settings, boxID, &v016Settings); err != nil {
		t.Fatalf("v0.1.6 decode failed on 0.1.7 settings: %v", err)
	}
	if v016Settings.Name != "Legacy" || v016Settings.Updates.Mode != "automatic" {
		t.Fatalf("v0.1.6 decode corrupted fields: %+v", v016Settings)
	}

	// History & undo work on settings.display changes.
	var history struct {
		Changes []struct{ ID, Operation string }
	}
	b.want(200, owner, "GET", "/changes", nil, &history)
	if len(history.Changes) == 0 || history.Changes[0].Operation != "updateSettings" {
		t.Fatalf("unexpected history: %+v", history.Changes)
	}
	b.want(204, owner, "POST", "/changes/"+history.Changes[0].ID+"/undo", nil, nil)
	b.want(200, owner, "GET", "/settings", nil, &settings)
	if settings.Display.Mode != "off" {
		t.Fatalf("undo did not restore display.mode=off: %+v", settings.Display)
	}

	// Admin-only RBAC: viewer and operator cannot read or change settings.display.
	for _, role := range []string{"viewer", "operator"} {
		var u struct{ ID string }
		b.want(201, owner, "POST", "/users", object{"username": role + "user", "role": role}, &u)
		tok := b.pairUser(owner, u.ID, role+"-phone")
		b.want(403, tok.Token, "GET", "/settings", nil, nil)
		b.want(403, tok.Token, "PATCH", "/settings", object{"display": object{"mode": "always"}}, nil)
	}

	// MCP exposes display in updateSettings, and does NOT expose display-socket endpoints.
	var agentTok newToken
	b.want(201, owner, "POST", "/tokens", object{"name": "helper", "role": "admin"}, &agentTok)
	session, err := b.mcp(agentTok.Token)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		session.Close()
		t.Fatal(err)
	}
	for _, tl := range tools.Tools {
		if strings.Contains(strings.ToLower(tl.Name), "display") {
			session.Close()
			t.Fatalf("MCP must not expose display-socket tool %q", tl.Name)
		}
	}
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "updateSettings",
		Arguments: object{"display": object{"mode": "always"}},
	})
	session.Close()
	if err != nil || res.IsError {
		t.Fatalf("MCP updateSettings display failed: err=%v res=%+v", err, res)
	}
	b.want(200, owner, "GET", "/settings", nil, &settings)
	if settings.Display.Mode != "always" {
		t.Fatalf("MCP did not save display.mode=always: %+v", settings.Display)
	}
}

func TestEntranceDistinguishesDisplayLocalAndTunnel(t *testing.T) {
	var mu sync.Mutex
	var gotLocal, gotDisplay, gotTunnel bool

	probe := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotLocal = r.Context().Value(localKey{}) != nil
		gotDisplay = r.Context().Value(displayKey{}) != nil
		gotTunnel = r.Context().Value(tunnelKey{}) != nil
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	local, display, tunnel := startUnixSockets(t, probe)

	check := func(name, path string, wantLocal, wantDisplay, wantTunnel bool) {
		t.Helper()
		resp, err := unixClient(path).Get("http://jiris/probe")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		mu.Lock()
		gl, gd, gt := gotLocal, gotDisplay, gotTunnel
		mu.Unlock()
		if gl != wantLocal || gd != wantDisplay || gt != wantTunnel {
			t.Fatalf("%s: got (local=%v display=%v tunnel=%v), want (%v %v %v)",
				name, gl, gd, gt, wantLocal, wantDisplay, wantTunnel)
		}
	}

	check("local.sock", local, true, false, false)
	check("display.sock", display, false, true, false)
	check("tunnel.sock", tunnel, false, false, true)

	// TCP connection gets none of the Unix entrance keys.
	tcpServer := httptest.NewUnstartedServer(probe)
	tcpServer.Config.ConnContext = Entrance(local, display)
	tcpServer.Start()
	defer tcpServer.Close()
	resp, err := tcpServer.Client().Get(tcpServer.URL + "/probe")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	mu.Lock()
	gl, gd, gt := gotLocal, gotDisplay, gotTunnel
	mu.Unlock()
	if gl || gd || gt {
		t.Fatalf("TCP got unix entrance keys: local=%v display=%v tunnel=%v", gl, gd, gt)
	}

	// Misconfigured identical path for local and display fails closed to displayKey (read-only).
	sameDir, err := os.MkdirTemp("", "jiris-same-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sameDir)
	samePath := filepath.Join(sameDir, "same.sock")
	ln, err := net.Listen("unix", samePath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: probe, ConnContext: Entrance(samePath, samePath)}
	go srv.Serve(ln)
	defer srv.Close()
	resp, err = unixClient(samePath).Get("http://jiris/probe")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	mu.Lock()
	gl, gd, gt = gotLocal, gotDisplay, gotTunnel
	mu.Unlock()
	if gl || !gd || gt {
		t.Fatalf("same path must fail closed to display: local=%v display=%v tunnel=%v", gl, gd, gt)
	}
}

func TestDisplayStateViewOnlySchemaOrderingAndWakeTimestamp(t *testing.T) {
	b := newBox(t)
	owner := b.owner()

	// Point SetupDone at a temporary path we control to test real file detection.
	doneFile := filepath.Join(t.TempDir(), "done")
	oldDone := SetupDone
	SetupDone = doneFile
	t.Cleanup(func() { SetupDone = oldDone })

	_, displaySock, _ := startUnixSockets(t, b.server.Handler())
	client := unixClient(displaySock)

	getState := func() (displayState, string) {
		t.Helper()
		resp, err := client.Get("http://jiris/api/v1/display/state")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("GET /api/v1/display/state: status=%d body=%s", resp.StatusCode, body)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}
		var st displayState
		if err := json.Unmarshal(body, &st); err != nil {
			t.Fatalf("decode display state: %v: %s", err, body)
		}
		return st, string(body)
	}

	// Initially: mode="off", setup_ready=false, empty cameras, last_wake_at=null.
	st, raw := getState()
	if st.Mode != "off" || st.SetupReady || len(st.Cameras) != 0 || st.LastWakeAt != nil {
		t.Fatalf("initial state: %+v raw=%s", st, raw)
	}
	if !strings.Contains(raw, `"cameras":[]`) || !strings.Contains(raw, `"last_wake_at":null`) {
		t.Fatalf("expected explicit empty cameras and null last_wake_at: %s", raw)
	}

	// Creating SetupDone flips setup_ready to true.
	if err := os.WriteFile(doneFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b.want(200, owner, "PATCH", "/settings", object{
		"display": object{"mode": "wake"},
		"home":    object{"latitude": 37.421999, "longitude": -122.084057},
	}, nil)

	// Start distinct main (640x360) and sub (320x180) test cameras.
	mainCam := testcam.StartWith(t, "libx264", "", "testsrc2=size=640x360:rate=10")
	subCam := testcam.StartWith(t, "libx264", "", "testsrc2=size=320x180:rate=10")

	var liveCam, offlineCam, disabledCam struct{ ID string }
	onvifURL := "http://192.0.2.50/onvif/device_service"
	b.want(201, owner, "POST", "/cameras", object{
		"name":      "Driveway",
		"username":  testcam.Username,
		"password":  testcam.Password,
		"onvif_url": onvifURL,
		"main":      object{"url": mainCam.URL},
		"sub":       object{"url": subCam.URL},
		"motion":    object{"masks": [][][2]float64{{{0, 0}, {0.2, 0}, {0.2, 0.2}}}},
		"zones":     []object{{"name": "SecretZone", "area": [][2]float64{{0, 0}, {1, 0}, {1, 1}}}},
	}, &liveCam)
	b.want(201, owner, "POST", "/cameras", object{
		"name":     "Backyard",
		"username": "camsecretuser",
		"password": "camsecretpassword",
		"main":     object{"url": "rtsp://127.0.0.1:1/backyard"},
	}, &offlineCam)
	b.want(201, owner, "POST", "/cameras", object{
		"name":    "Indoor",
		"enabled": false,
		"main":    object{"url": "rtsp://192.0.2.9/indoor"},
	}, &disabledCam)

	// Wait for liveCam main stream to come online, and open its sub-stream once so sub dimensions are populated.
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if b.manager.Status(liveCam.ID).State == "online" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("liveCam did not come online: %+v", b.manager.Status(liveCam.ID))
		}
	}
	feed, err := b.manager.Watch(t.Context(), liveCam.ID, true)
	if err != nil {
		t.Fatalf("watch sub stream: %v", err)
	}
	feed.Close()

	// Reorder cameras: Backyard first, then Driveway.
	b.want(204, owner, "PUT", "/cameras/order", []string{offlineCam.ID, liveCam.ID, disabledCam.ID}, nil)

	st, raw = getState()
	if st.Mode != "wake" || !st.SetupReady {
		t.Fatalf("mode/setup_ready mismatch: %+v", st)
	}
	if len(st.Cameras) != 2 {
		t.Fatalf("expected 2 enabled cameras (disabled omitted), got %d: %+v", len(st.Cameras), st.Cameras)
	}
	if st.Cameras[0].ID != offlineCam.ID || st.Cameras[0].Name != "Backyard" || st.Cameras[0].Online {
		t.Fatalf("camera[0] mismatch: %+v", st.Cameras[0])
	}
	if st.Cameras[1].ID != liveCam.ID || st.Cameras[1].Name != "Driveway" || !st.Cameras[1].Online ||
		st.Cameras[1].MainWidth != 640 || st.Cameras[1].MainHeight != 360 ||
		st.Cameras[1].SubWidth != 320 || st.Cameras[1].SubHeight != 180 {
		t.Fatalf("camera[1] mismatch: %+v", st.Cameras[1])
	}

	// Verify NO credentials, URLs, masks, zones, or private settings appear anywhere in the payload.
	for _, secret := range []string{
		"rtsp://", testcam.Password, testcam.Username, "camsecretuser", "camsecretpassword",
		"onvif", "192.0.2.50", "192.0.2.9", "SecretZone", "masks", "zones", "Indoor",
		"37.421999", "-122.084057", "tunnel",
	} {
		if strings.Contains(raw, secret) {
			t.Fatalf("display/state leaked %q: %s", secret, raw)
		}
	}

	// Verify exact JSON keys on each camera object.
	var generic struct {
		Cameras []map[string]any `json:"cameras"`
	}
	if err := json.Unmarshal([]byte(raw), &generic); err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"id", "main_height", "main_width", "name", "online", "sub_height", "sub_width"}
	for _, camObj := range generic.Cameras {
		keys := make([]string, 0, len(camObj))
		for k := range camObj {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, wantKeys) {
			t.Fatalf("unexpected camera JSON keys: got %v, want %v", keys, wantKeys)
		}
	}

	// last_wake_at ignores raw "motion" and tracks only detected non-motion objects.
	base := time.Date(2027, 5, 1, 10, 0, 0, 0, time.UTC)
	b.event(liveCam.ID, "motion", base)
	st, _ = getState()
	if st.LastWakeAt != nil {
		t.Fatalf("motion event must not set last_wake_at: %+v", st.LastWakeAt)
	}

	tPerson := base.Add(1 * time.Minute)
	b.event(liveCam.ID, "person", tPerson)
	st, _ = getState()
	if st.LastWakeAt == nil || !st.LastWakeAt.Equal(tPerson) {
		t.Fatalf("person event last_wake_at = %v, want %v", st.LastWakeAt, tPerson)
	}

	// Newer raw motion must NOT advance last_wake_at.
	b.event(liveCam.ID, "motion", base.Add(2*time.Minute))
	st, _ = getState()
	if st.LastWakeAt == nil || !st.LastWakeAt.Equal(tPerson) {
		t.Fatalf("newer motion overwrote last_wake_at: got %v, want %v", st.LastWakeAt, tPerson)
	}

	// Newer non-motion objects (dog, package) DO advance last_wake_at.
	tDog := base.Add(3 * time.Minute)
	b.event(liveCam.ID, "dog", tDog)
	st, _ = getState()
	if st.LastWakeAt == nil || !st.LastWakeAt.Equal(tDog) {
		t.Fatalf("dog event last_wake_at = %v, want %v", st.LastWakeAt, tDog)
	}
	tPkg := base.Add(4 * time.Minute)
	b.event(liveCam.ID, "package", tPkg)
	st, _ = getState()
	if st.LastWakeAt == nil || !st.LastWakeAt.Equal(tPkg) {
		t.Fatalf("package event last_wake_at = %v, want %v", st.LastWakeAt, tPkg)
	}

	// A profile disabling offlineCam hides it from display/state too.
	var prof struct{ ID string }
	b.want(201, owner, "POST", "/profiles", object{
		"name":             "Quiet",
		"camera_overrides": object{offlineCam.ID: object{"enabled": false}},
	}, &prof)
	b.want(204, owner, "POST", "/profiles/"+prof.ID+"/activate", nil, nil)
	st, _ = getState()
	if len(st.Cameras) != 1 || st.Cameras[0].ID != liveCam.ID {
		t.Fatalf("profile-disabled camera still in display/state: %+v", st.Cameras)
	}
}

type sseMessage struct {
	event string
	data  string
}

func TestDisplayEventsSSEStateWakeAndKeepalive(t *testing.T) {
	b := newBox(t)
	b.server.Events.Beat = 40 * time.Millisecond
	var ready atomic.Bool
	b.server.SetupReady = func() bool { return ready.Load() }

	owner := b.owner()
	door := b.offline(owner, "Door")

	_, displaySock, _ := startUnixSockets(t, b.server.Handler())
	client := unixClient(displaySock)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://jiris/api/v1/display/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET /api/v1/display/events: status=%d header=%v body=%s", resp.StatusCode, resp.Header, body)
	}

	msgs := make(chan sseMessage, 64)
	comments := make(chan string, 64)
	var rawBuf strings.Builder
	var rawMu sync.Mutex

	go func() {
		scanner := bufio.NewScanner(resp.Body)
		var curEvent, curData string
		for scanner.Scan() {
			line := scanner.Text()
			rawMu.Lock()
			rawBuf.WriteString(line + "\n")
			rawMu.Unlock()
			switch {
			case strings.HasPrefix(line, ":"):
				select {
				case comments <- strings.TrimSpace(strings.TrimPrefix(line, ":")):
				default:
				}
			case strings.HasPrefix(line, "event: "):
				curEvent = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				curData = strings.TrimPrefix(line, "data: ")
			case line == "":
				if curEvent != "" {
					msgs <- sseMessage{event: curEvent, data: curData}
					curEvent, curData = "", ""
				}
			}
		}
		close(msgs)
	}()

	waitComment := func(want string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case c := <-comments:
				if c == want {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for SSE comment %q", want)
			}
		}
	}
	waitEvent := func(wantEvent string) sseMessage {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case m, ok := <-msgs:
				if !ok {
					t.Fatalf("SSE stream closed while waiting for %q", wantEvent)
				}
				if m.event == wantEvent {
					return m
				}
				t.Fatalf("unexpected SSE event %q (want %q): %s", m.event, wantEvent, m.data)
			case <-deadline:
				t.Fatalf("timed out waiting for SSE event %q", wantEvent)
			}
		}
	}

	// Handshake + periodic keepalive.
	waitComment("hello")
	waitComment("keepalive")

	// 1. Settings display.mode change emits event: state.
	b.want(200, owner, "PATCH", "/settings", object{"display": object{"mode": "wake"}}, nil)
	m := waitEvent("state")
	var st displayState
	if err := json.Unmarshal([]byte(m.data), &st); err != nil || st.Mode != "wake" || st.SetupReady {
		t.Fatalf("state after display.mode change: %v %+v (%s)", err, st, m.data)
	}

	// 2. Setup readiness transition emits event: state.
	ready.Store(true)
	m = waitEvent("state")
	if err := json.Unmarshal([]byte(m.data), &st); err != nil || !st.SetupReady {
		t.Fatalf("state after setup_ready flip: %v %+v (%s)", err, st, m.data)
	}

	// 3. Unrelated settings change (home coordinates) emits NOTHING.
	b.want(200, owner, "PATCH", "/settings", object{"home": object{"latitude": 37.421999, "longitude": -122.084057}}, nil)

	// 4. Raw "motion" event.started, plus event.updated and event.ended, emit NO wake.
	now := time.Now().UTC().Truncate(time.Second)
	b.server.Events.Send("event.started", door, model.Event{ID: "m1", CameraID: door, Label: "motion", StartedAt: now, Note: "private-motion"})
	b.server.Events.Send("event.updated", door, model.Event{ID: "p0", CameraID: door, Label: "person", StartedAt: now, Note: "private-update", Starred: true})
	b.server.Events.Send("event.ended", door, model.Event{ID: "p0", CameraID: door, Label: "person", StartedAt: now, Note: "private-end"})

	// 5. Real detected objects (person, dog, car) emit event: wake with minimal non-private payload.
	for _, label := range []string{"person", "dog", "car"} {
		ev := model.Event{
			ID:        "ev-" + label,
			CameraID:  door,
			Label:     label,
			Score:     0.94,
			Zones:     []string{"porch"},
			Box:       []float64{0.1, 0.2, 0.3, 0.4},
			StartedAt: now,
			Starred:   true,
			Reviewed:  true,
			Note:      "private-note-" + label,
		}
		b.server.Events.Send("event.started", door, ev)
		wm := waitEvent("wake")
		var wake map[string]any
		if err := json.Unmarshal([]byte(wm.data), &wake); err != nil {
			t.Fatalf("decode wake: %v: %s", err, wm.data)
		}
		if wake["camera_id"] != door || wake["label"] != label || wake["at"] == "" {
			t.Fatalf("unexpected wake payload: %v", wake)
		}
		if len(wake) != 3 {
			t.Fatalf("wake payload has extra fields: %v", wake)
		}
	}

	// 6. Camera online state change and sub-stream dimension discovery emit event: state
	// (and internal display.sub events never leak to public /api/v1/stream).
	pubReq, _ := http.NewRequestWithContext(ctx, "GET", b.url+"/api/v1/stream", nil)
	pubReq.Header.Set("Authorization", "Bearer "+owner)
	pubResp, err := http.DefaultClient.Do(pubReq)
	if err != nil {
		t.Fatal(err)
	}
	defer pubResp.Body.Close()
	var pubBuf strings.Builder
	var pubMu sync.Mutex
	go func() {
		sc := bufio.NewScanner(pubResp.Body)
		for sc.Scan() {
			pubMu.Lock()
			pubBuf.WriteString(sc.Text() + "\n")
			pubMu.Unlock()
		}
	}()

	cam := testcam.StartWith(t, "libx264", "", "testsrc2=size=640x360:rate=10")
	subCam := testcam.StartWith(t, "libx264", "", "testsrc2=size=320x180:rate=10")
	// Disable motion/detect so Watcher does not pre-open the sub-stream before we test SubChanged below.
	liveID := b.addCamera(owner, cam, object{
		"name":   "Porch",
		"sub":    object{"url": subCam.URL},
		"motion": object{"enabled": false},
		"detect": object{"enabled": false},
	})
	// Wait until we observe online=true on display/events.
	gotOnline := false
	deadline := time.After(15 * time.Second)
	for !gotOnline {
		select {
		case m, ok := <-msgs:
			if !ok {
				t.Fatal("SSE closed before camera came online")
			}
			if m.event != "state" {
				t.Fatalf("unexpected event %q while waiting for camera online", m.event)
			}
			var s displayState
			if err := json.Unmarshal([]byte(m.data), &s); err != nil {
				t.Fatal(err)
			}
			for _, c := range s.Cameras {
				if c.ID == liveID && c.Online {
					gotOnline = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for event: state with online=true")
		}
	}

	// Open the sub-stream once so sub dimensions (320x180) are discovered and pushed via event: state.
	feed, err := b.manager.Watch(t.Context(), liveID, true)
	if err != nil {
		t.Fatal(err)
	}
	feed.Close()
	gotSubDims := false
	deadline = time.After(10 * time.Second)
	for !gotSubDims {
		select {
		case m, ok := <-msgs:
			if !ok {
				t.Fatal("SSE closed before sub dimensions arrived")
			}
			if m.event != "state" {
				continue
			}
			var s displayState
			if err := json.Unmarshal([]byte(m.data), &s); err != nil {
				t.Fatal(err)
			}
			for _, c := range s.Cameras {
				if c.ID == liveID && c.SubWidth == 320 && c.SubHeight == 180 {
					gotSubDims = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for event: state with sub dimensions")
		}
	}

	// Stop the camera and confirm event: state arrives with online=false.
	cam.Stop()
	gotOffline := false
	deadline = time.After(15 * time.Second)
	for !gotOffline {
		select {
		case m, ok := <-msgs:
			if !ok {
				t.Fatal("SSE closed before camera went offline")
			}
			if m.event != "state" {
				continue
			}
			var s displayState
			if err := json.Unmarshal([]byte(m.data), &s); err != nil {
				t.Fatal(err)
			}
			for _, c := range s.Cameras {
				if c.ID == liveID && !c.Online {
					gotOffline = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for event: state with online=false")
		}
	}

	// Verify internal display.sub events never leaked to public /api/v1/stream.
	pubMu.Lock()
	pubTranscript := pubBuf.String()
	pubMu.Unlock()
	if strings.Contains(pubTranscript, "display.sub") {
		t.Fatalf("public /api/v1/stream leaked display.sub:\n%s", pubTranscript)
	}

	// Verify ZERO private data ever appeared on the display SSE stream.
	rawMu.Lock()
	transcript := rawBuf.String()
	rawMu.Unlock()
	for _, leak := range []string{
		"37.421999", "-122.084057", "private-motion", "private-update", "private-end",
		"private-note-", "porch", "starred", "reviewed", "somebody_home", "phone_state",
		"rtsp://", testcam.Password,
	} {
		if strings.Contains(transcript, leak) {
			t.Fatalf("display SSE leaked %q:\n%s", leak, transcript)
		}
	}
}

func TestDisplaySocketLiveStream(t *testing.T) {
	b := newBox(t)
	owner := b.owner()

	mainCam := testcam.StartWith(t, "libx264", "", "testsrc2=size=640x360:rate=10")
	subCam := testcam.StartWith(t, "libx264", "", "testsrc2=size=320x180:rate=10")
	id := b.addCamera(owner, mainCam, object{"sub": object{"url": subCam.URL}})
	var disabled struct{ ID string }
	b.want(201, owner, "POST", "/cameras", object{
		"name":    "Disabled",
		"enabled": false,
		"main":    object{"url": "rtsp://192.0.2.8/off"},
	}, &disabled)

	// Wait until mainCam is online.
	b.picture(owner, "/cameras/"+id+"/snapshot?width=64")

	_, displaySock, tunnelSock := startUnixSockets(t, b.server.Handler())
	displayClient := unixClient(displaySock)

	readStream := func(query string) []entry {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "GET", "http://jiris/api/v1/cameras/"+id+"/live/stream"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Explicitly NO Authorization header!
		resp, err := displayClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != direct.Type || resp.Header.Get("Cache-Control") != "no-store" {
			text, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s: status=%d header=%v body=%s", query, resp.StatusCode, resp.Header, text)
		}
		var list []entry
		for len(of(list, direct.Picture)) < 5 {
			var head [direct.Head]byte
			if _, err := io.ReadFull(resp.Body, head[:]); err != nil {
				t.Fatal(err)
			}
			e := entry{
				kind:  head[0],
				flags: head[1],
				at:    time.UnixMicro(int64(binary.BigEndian.Uint64(head[8:]))),
				data:  make([]byte, binary.BigEndian.Uint32(head[4:])),
			}
			if _, err := io.ReadFull(resp.Body, e.data); err != nil {
				t.Fatal(err)
			}
			list = append(list, e)
		}
		return list
	}

	for _, q := range []string{"?stream=sub", "?stream=main"} {
		list := readStream(q)
		pics := of(list, direct.Picture)
		if len(list) == 0 || list[0].kind != direct.VideoSettings || len(pics) < 5 || pics[0].flags != direct.Key {
			t.Fatalf("%s: bad direct stream: len=%d first=%v", q, len(list), list[0].kind)
		}
		if decoded := decodes(t, list); decoded < 5 {
			t.Fatalf("%s: ffmpeg decoded only %d frames", q, decoded)
		}
	}

	// Nonexistent camera -> 404; disabled camera -> 503.
	resp, err := displayClient.Get("http://jiris/api/v1/cameras/doesnotexist/live/stream?stream=sub")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("nonexistent camera on display.sock: status=%d, want 404", resp.StatusCode)
	}
	resp, err = displayClient.Get("http://jiris/api/v1/cameras/" + disabled.ID + "/live/stream?stream=sub")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatalf("disabled camera on display.sock: status=%d, want 503", resp.StatusCode)
	}

	// Unauthenticated live/stream MUST STILL be rejected (401) over HTTP, HTTPS, and tunnel!
	b.want(401, "", "GET", "/cameras/"+id+"/live/stream?stream=sub", nil, nil)
	if code, _ := b.directHTTPS("192.0.2.42:1234", "", "GET", "/cameras/"+id+"/live/stream?stream=sub", nil); code != 401 {
		t.Fatalf("unauthenticated HTTPS live/stream: status=%d, want 401", code)
	}
	resp, err = unixClient(tunnelSock).Get("http://jiris/api/v1/cameras/" + id + "/live/stream?stream=sub")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("unauthenticated tunnel live/stream: status=%d, want 401", resp.StatusCode)
	}
}

func TestDisplaySocketStrictRefusalAndIsolation(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	door := b.offline(owner, "Door")
	ev := b.event(door, "person", time.Now().UTC())

	localSock, displaySock, tunnelSock := startUnixSockets(t, b.server.Handler())
	displayClient := unixClient(displaySock)
	localClient := unixClient(localSock)
	tunnelClient := unixClient(tunnelSock)

	// 1. Exhaustive refusal of every disallowed route on display.sock — both WITHOUT auth
	// and even WITH a valid admin Bearer token!
	refusedGETs := []string{
		"/api/v1/settings",
		"/api/v1/cameras",
		"/api/v1/cameras/" + door,
		"/api/v1/cameras/" + door + "/snapshot",
		"/api/v1/cameras/" + door + "/live/index.m3u8",
		"/api/v1/cameras/" + door + "/recording/stream?from=2027-01-01T00:00:00Z",
		"/api/v1/cameras/" + door + "/recording/index.m3u8?from=2027-01-01T00:00:00Z&to=2027-01-01T01:00:00Z",
		"/api/v1/cameras/" + door + "/recording/strip?from=2027-01-01T00:00:00Z&to=2027-01-01T01:00:00Z",
		"/api/v1/recordings/" + door,
		"/api/v1/events",
		"/api/v1/events/" + ev.ID,
		"/api/v1/events/" + ev.ID + "/thumbnail",
		"/api/v1/users",
		"/api/v1/changes",
		"/api/v1/tokens",
		"/api/v1/me",
		"/api/v1/me/notifications",
		"/api/v1/stream",
		"/api/v1/system",
		"/api/v1/health",
		"/api/v1/alert-rules",
		"/api/v1/profiles",
		"/api/v1/exports",
		"/api/v1/timeline?from=2027-01-01T00:00:00Z&to=2027-01-01T01:00:00Z",
		"/api/v1/local",
		"/api/v1/update",
		"/api/v1/detection",
		"/api/v1/detectors",
		"/.well-known/apple-app-site-association",
		"/mcp",
		"/",
		"/api/v1/display/state/",
		"/api/v1/display/events/",
		"/api/v1/cameras/../settings",
		"/api/v1/display/../settings",
		"/api/v1/cameras/a%2Fb/live/stream",
		"/api/v1/cameras/./live/stream",
		"/api/v1/cameras/../live/stream",
		"/api/v1/cameras//live/stream",
	}
	for _, path := range refusedGETs {
		for _, tok := range []string{"", owner} {
			req, err := http.NewRequest("GET", "http://jiris"+path, nil)
			if err != nil {
				t.Fatal(path, err)
			}
			if tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
			resp, err := displayClient.Do(req)
			if err != nil {
				t.Fatalf("GET %s (auth=%v): %v", path, tok != "", err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 403 && resp.StatusCode != 404 {
				t.Fatalf("display.sock MUST refuse GET %s (auth=%v): got %d: %s", path, tok != "", resp.StatusCode, body)
			}
		}
	}

	// 2. Exhaustive refusal of every non-GET method on display.sock (including on the allowed paths!).
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"} {
		for _, path := range []string{
			"/api/v1/display/state",
			"/api/v1/display/events",
			"/api/v1/cameras/" + door + "/live/stream",
			"/api/v1/settings",
			"/mcp",
		} {
			req, err := http.NewRequest(method, "http://jiris"+path, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(method, path, err)
			}
			req.Header.Set("Authorization", "Bearer "+owner)
			resp, err := displayClient.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 403 && resp.StatusCode != 404 {
				t.Fatalf("display.sock MUST refuse %s %s: got %d: %s", method, path, resp.StatusCode, body)
			}
		}
	}

	// 3. /api/v1/display/state and /api/v1/display/events MUST be refused over tunnel, HTTP, HTTPS, and local.sock!
	for _, path := range []string{"/display/state", "/display/events"} {
		// Over Cloudflare tunnel (without token AND with admin token).
		for _, tok := range []string{"", owner} {
			req, _ := http.NewRequest("GET", "http://jiris/api/v1"+path, nil)
			if tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
			resp, err := tunnelClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 403 && resp.StatusCode != 404 {
				t.Fatalf("tunnel GET %s (auth=%v): got %d, want 403/404", path, tok != "", resp.StatusCode)
			}
		}
		// Over direct HTTPS (without token AND with admin token).
		for _, tok := range []string{"", owner} {
			code, _ := b.directHTTPS("192.0.2.42:4321", tok, "GET", path, nil)
			if code != 403 && code != 404 {
				t.Fatalf("HTTPS GET %s (auth=%v): got %d, want 403/404", path, tok != "", code)
			}
		}
		// Over loopback HTTP (without token AND with admin token).
		for _, tok := range []string{"", owner} {
			code, _ := b.ask(tok, "GET", path, nil, nil)
			if code != 403 && code != 404 {
				t.Fatalf("HTTP GET %s (auth=%v): got %d, want 403/404", path, tok != "", code)
			}
		}
		// Over plain non-local HTTP -> 403 use_https.
		req := httptest.NewRequest("GET", "/api/v1"+path, nil)
		req.RemoteAddr = "192.0.2.42:4321"
		w := httptest.NewRecorder()
		b.server.Handler().ServeHTTP(w, req)
		if w.Code != 403 {
			t.Fatalf("plain HTTP GET %s: got %d, want 403", path, w.Code)
		}
		// Over local.sock -> 404 (display endpoints are display.sock-only).
		resp, err := localClient.Get("http://jiris/api/v1" + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 403 && resp.StatusCode != 404 {
			t.Fatalf("local.sock GET %s: got %d, want 403/404", path, resp.StatusCode)
		}
	}
}
