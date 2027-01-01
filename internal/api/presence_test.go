package api

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (b *box) directHTTPS(remoteAddr, token, method, path string, body any) (int, string) {
	b.Helper()
	var in io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		in = bytes.NewReader(data)
	}
	r := httptest.NewRequest(method, "/api/v1"+path, in)
	r.RemoteAddr = remoteAddr
	r.TLS = &tls.ConnectionState{}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	b.server.Handler().ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (b *box) pairUser(ownerToken, userID, device string) newToken {
	b.Helper()
	var code struct{ Code string }
	b.want(201, ownerToken, "POST", "/pairing-codes", object{"user_id": userID}, &code)
	var tok newToken
	b.want(200, "", "POST", "/pair", object{"code": code.Code, "device_name": device}, &tok)
	return tok
}

func TestPresenceLANValidationOwnershipAndMonotonicAt(t *testing.T) {
	b := newBox(t)
	now := time.Date(2027, 6, 15, 14, 0, 0, 0, time.UTC)
	b.server.Now = func() time.Time { return now }
	b.server.Alerts.Now = func() time.Time { return now }
	b.server.LocalSubnets = func() []netip.Prefix {
		return []netip.Prefix{
			netip.MustParsePrefix("192.0.2.0/24"),
			netip.MustParsePrefix("2001:db8:1::/64"),
		}
	}

	owner := b.owner()
	ownerUID := ownerID(b, owner)
	phone2 := b.pairUser(owner, ownerUID, "drawer-phone")

	// Unauthenticated requests to all 6 new endpoints return 401.
	for _, ep := range [][2]string{
		{"GET", "/me/notifications"},
		{"PATCH", "/me/notifications"},
		{"PUT", "/me/presence"},
		{"DELETE", "/me/presence"},
		{"PUT", "/me/mutes/x"},
		{"DELETE", "/me/mutes/x"},
	} {
		b.want(401, "", ep[0], ep[1], nil, nil)
		b.want(401, "jiris_bad", ep[0], ep[1], nil, nil)
	}

	lanBody := object{"state": "home", "source": "lan", "at": now.Format(time.RFC3339)}

	// source: "lan" refused from Cloudflare tunnel.
	if code, text := b.away("198.51.100.1", owner, "PUT", "/me/presence", lanBody); code != 403 || !strings.Contains(text, "not_local") {
		t.Fatalf("tunnel lan: code=%d body=%s", code, text)
	}
	// source: "lan" refused from 100.64.0.0/10 (Tailscale IPv4), both plain and HTTPS, and IPv4-mapped.
	tsIPv4 := tailnet[0].Addr().Next().String()
	for _, addr := range []string{tsIPv4 + ":4321", "[::ffff:" + tsIPv4 + "]:4321", "[fd7a:115c:a1e0::1]:4321"} {
		if code, text := b.directHTTPS(addr, owner, "PUT", "/me/presence", lanBody); code != 403 || !strings.Contains(text, "not_local") {
			t.Fatalf("tailnet %s lan: code=%d body=%s", addr, code, text)
		}
		// Plain HTTP on Tailscale is allowed by protected(), still rejected by isLocalLAN.
		data, _ := json.Marshal(lanBody)
		r := httptest.NewRequest("PUT", "/api/v1/me/presence", bytes.NewReader(data))
		r.RemoteAddr = addr
		r.Header.Set("Authorization", "Bearer "+owner)
		w := httptest.NewRecorder()
		b.server.Handler().ServeHTTP(w, r)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "not_local") {
			t.Fatalf("tailnet plain HTTP %s lan: code=%d body=%s", addr, w.Code, w.Body.String())
		}
	}
	// source: "lan" refused from off-subnet IPs and loopback.
	for _, addr := range []string{"198.51.100.20:4321", "203.0.113.5:4321", "[2001:db8:2::10]:4321", "127.0.0.1:4321"} {
		if code, text := b.directHTTPS(addr, owner, "PUT", "/me/presence", lanBody); code != 403 || !strings.Contains(text, "not_local") {
			t.Fatalf("off-subnet %s lan: code=%d body=%s", addr, code, text)
		}
	}
	// source: "lan" with state != "home" returns 422.
	if code, _ := b.directHTTPS("192.0.2.42:4321", owner, "PUT", "/me/presence", object{"state": "away", "source": "lan", "at": now.Format(time.RFC3339)}); code != 422 {
		t.Fatalf("lan away: code=%d, want 422", code)
	}

	// source: "lan" ACCEPTED from real local interface subnet (IPv4, IPv4-mapped, IPv6).
	for _, addr := range []string{"192.0.2.42:4321", "[::ffff:192.0.2.42]:4321", "[2001:db8:1::42]:4321"} {
		code, text := b.directHTTPS(addr, owner, "PUT", "/me/presence", lanBody)
		if code != 200 || !strings.Contains(text, `"state":"home"`) {
			t.Fatalf("local subnet %s lan: code=%d body=%s", addr, code, text)
		}
	}

	// Phone ownership: phone2 cannot hijack via fence or lan (409), only via app (200).
	if code, _ := b.directHTTPS("192.0.2.43:4321", phone2.Token, "PUT", "/me/presence", object{"state": "home", "source": "lan", "at": now.Add(time.Second).Format(time.RFC3339)}); code != 409 {
		t.Fatalf("other phone lan: code=%d, want 409", code)
	}
	b.want(409, phone2.Token, "PUT", "/me/presence", object{"state": "home", "source": "fence", "at": now.Add(time.Second).Format(time.RFC3339)}, nil)
	b.want(200, phone2.Token, "PUT", "/me/presence", object{"state": "away", "source": "app", "at": now.Add(time.Second).Format(time.RFC3339)}, nil)

	// Future `at` is clamped to server `now`, so future clock never locks out later reports.
	var resp presenceResponse
	b.want(200, phone2.Token, "PUT", "/me/presence", object{"state": "away", "source": "app", "at": now.Add(2 * time.Hour).Format(time.RFC3339)}, &resp)
	if !resp.At.Equal(now) {
		t.Fatalf("future at was not clamped: got %s, want %s", resp.At, now)
	}
	// Strictly older `at` from same phone is rejected with 409 and does not overwrite state.
	b.want(409, phone2.Token, "PUT", "/me/presence", object{"state": "home", "source": "fence", "at": now.Add(-time.Second).Format(time.RFC3339)}, nil)
	// Equal `at` with source "lan" is accepted with 200 {state: "home"}.
	code, text := b.directHTTPS("192.0.2.43:4321", phone2.Token, "PUT", "/me/presence", object{"state": "home", "source": "lan", "at": now.Format(time.RFC3339)})
	if code != 200 || !strings.Contains(text, `"state":"home"`) {
		t.Fatalf("equal-at lan: code=%d body=%s", code, text)
	}
	// Phone 1 calling DELETE /me/presence is a no-op because Phone 2 owns the row.
	b.want(204, owner, "DELETE", "/me/presence", nil, nil)
	var notif notificationsResponse
	b.want(200, phone2.Token, "GET", "/me/notifications", nil, &notif)
	if notif.PhoneState != "home" {
		t.Fatalf("non-owner DELETE removed phone2's presence: %+v", notif)
	}
	// Phone 2 calling DELETE /me/presence removes its row cleanly.
	b.want(204, phone2.Token, "DELETE", "/me/presence", nil, nil)
	b.want(200, phone2.Token, "GET", "/me/notifications", nil, &notif)
	if notif.PhoneState != "unknown" || notif.SomebodyHome == nil || *notif.SomebodyHome {
		t.Fatalf("after DELETE /me/presence: %+v", notif)
	}
}

func TestAuthPrivacyIsolationLoggingAndChanges(t *testing.T) {
	// Capture all slog output during the test to verify coordinates and presence are never logged.
	var logBuf bytes.Buffer
	var logMu sync.Mutex
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lockedWriter{mu: &logMu, w: &logBuf}, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })

	b := newBox(t)
	now := time.Date(2027, 6, 15, 14, 0, 0, 0, time.UTC)
	b.server.Now = func() time.Time { return now }
	b.server.Alerts.Now = func() time.Time { return now }

	owner := b.owner()
	door := b.offline(owner, "Door")
	yard := b.offline(owner, "Yard")

	// Create an unrestricted household member (bob) and a restricted user (guest, sees only door).
	var bobUser, guestUser struct{ ID string }
	b.want(201, owner, "POST", "/users", object{"username": "bob", "role": "viewer"}, &bobUser)
	b.want(201, owner, "POST", "/users", object{"username": "guest", "role": "viewer", "camera_ids": []string{door}}, &guestUser)
	bob := b.pairUser(owner, bobUser.ID, "bob-phone")
	guest := b.pairUser(owner, guestUser.ID, "guest-phone")

	// Create an agent token for owner.
	var agentTok newToken
	b.want(201, owner, "POST", "/tokens", object{"name": "helper", "role": "admin"}, &agentTok)

	// Configure settings.home (admin only). Viewer gets 403.
	b.want(403, bob.Token, "PATCH", "/settings", object{"home": object{"latitude": 37.421999, "longitude": -122.084057}}, nil)
	b.want(422, owner, "PATCH", "/settings", object{"home": object{"latitude": 37.421999, "longitude": -122.084057, "radius_m": 50}}, nil)
	b.want(200, owner, "PATCH", "/settings", object{"home": object{"latitude": 37.421999, "longitude": -122.084057}}, nil)

	// Owner defaults before saving any notification prefs.
	var ownerNotif notificationsResponse
	b.want(200, owner, "GET", "/me/notifications", nil, &ownerNotif)
	if ownerNotif.QuietWhenHome || ownerNotif.Night == nil || ownerNotif.Night.From != "23:00" || ownerNotif.Night.To != "06:00" {
		t.Fatalf("unexpected defaults: %+v", ownerNotif)
	}
	if ownerNotif.Home == nil || ownerNotif.Home.RadiusM != 200 || *ownerNotif.Home.Latitude != 37.421999 || *ownerNotif.Home.Longitude != -122.084057 {
		t.Fatalf("owner phone should see home: %+v", ownerNotif.Home)
	}
	if ownerNotif.SomebodyHome == nil || *ownerNotif.SomebodyHome {
		t.Fatalf("nobody home yet: %+v", ownerNotif.SomebodyHome)
	}

	// Owner reports home; bob updates his own prefs and mutes yard.
	b.want(200, owner, "PUT", "/me/presence", object{"state": "home", "source": "app", "at": now.Format(time.RFC3339)}, nil)
	b.want(200, bob.Token, "PATCH", "/me/notifications", object{"quiet_when_home": true, "night": nil}, nil)
	b.want(200, bob.Token, "PUT", "/me/mutes/"+yard, object{"minutes": 30}, nil)

	// Bob (unrestricted phone) sees home, somebody_home=true, his own prefs/mutes, and phone_state=unknown (not owner's state!).
	var bobNotif notificationsResponse
	b.want(200, bob.Token, "GET", "/me/notifications", nil, &bobNotif)
	if !bobNotif.QuietWhenHome || bobNotif.Night != nil || len(bobNotif.Mutes) != 1 || bobNotif.Mutes[0].CameraID != yard {
		t.Fatalf("bob prefs/mutes: %+v", bobNotif)
	}
	if bobNotif.Home == nil || bobNotif.SomebodyHome == nil || !*bobNotif.SomebodyHome || bobNotif.PhoneState != "unknown" {
		t.Fatalf("bob presence/home: %+v", bobNotif)
	}
	// Owner does NOT see bob's prefs or bob's mutes.
	b.want(200, owner, "GET", "/me/notifications", nil, &ownerNotif)
	if ownerNotif.QuietWhenHome || ownerNotif.Night == nil || len(ownerNotif.Mutes) != 0 || ownerNotif.PhoneState != "home" {
		t.Fatalf("isolation broken for owner: %+v", ownerNotif)
	}

	// Restricted user (guest): home=null, somebody_home=null, 404 on hidden camera yard, 200 on visible door.
	var guestNotif notificationsResponse
	b.want(200, guest.Token, "GET", "/me/notifications", nil, &guestNotif)
	if guestNotif.Home != nil || guestNotif.SomebodyHome != nil {
		t.Fatalf("restricted user leaked home/somebody_home: %+v", guestNotif)
	}
	b.want(404, guest.Token, "PUT", "/me/mutes/"+yard, object{"minutes": 15}, nil)
	b.want(404, guest.Token, "DELETE", "/me/mutes/"+yard, nil, nil)
	b.want(404, guest.Token, "PUT", "/me/mutes/doesnotexist", object{"minutes": 15}, nil)
	b.want(200, guest.Token, "PUT", "/me/mutes/"+door, object{"minutes": 15}, nil)
	b.want(204, guest.Token, "DELETE", "/me/mutes/"+door, nil, nil)

	// Restricted user reporting home does NOT make somebody_home true for household members!
	b.want(204, owner, "DELETE", "/me/presence", nil, nil)
	b.want(200, guest.Token, "PUT", "/me/presence", object{"state": "home", "source": "app", "at": now.Format(time.RFC3339)}, nil)
	b.want(200, bob.Token, "GET", "/me/notifications", nil, &bobNotif)
	if bobNotif.SomebodyHome == nil || *bobNotif.SomebodyHome {
		t.Fatalf("restricted user must not count as somebody_home: %+v", bobNotif.SomebodyHome)
	}
	// Restore owner home for agent checks below.
	b.want(200, owner, "PUT", "/me/presence", object{"state": "home", "source": "app", "at": now.Format(time.RFC3339)}, nil)

	// Agent token: 403 on PUT/DELETE /me/presence; works on GET/PATCH /me/notifications (home=null, somebody_home=null, phone_state=unknown) and mutes.
	b.want(403, agentTok.Token, "PUT", "/me/presence", object{"state": "home", "source": "app", "at": now.Format(time.RFC3339)}, nil)
	b.want(403, agentTok.Token, "DELETE", "/me/presence", nil, nil)
	var agentNotif notificationsResponse
	b.want(200, agentTok.Token, "GET", "/me/notifications", nil, &agentNotif)
	if agentNotif.Home != nil || agentNotif.SomebodyHome != nil || agentNotif.PhoneState != "unknown" {
		t.Fatalf("agent token leaked home/presence: %+v", agentNotif)
	}
	b.want(200, agentTok.Token, "PATCH", "/me/notifications", object{"quiet_when_home": true, "night": object{"from": "22:30", "to": "06:30"}}, &agentNotif)
	if !agentNotif.QuietWhenHome || agentNotif.Night == nil || agentNotif.Night.From != "22:30" {
		t.Fatalf("agent PATCH /me/notifications failed: %+v", agentNotif)
	}
	b.want(422, agentTok.Token, "PUT", "/me/mutes/"+door, object{"minutes": 0}, nil)
	b.want(422, agentTok.Token, "PUT", "/me/mutes/"+door, object{"minutes": 1441}, nil)
	b.want(200, agentTok.Token, "PUT", "/me/mutes/"+door, object{"minutes": 60}, nil)
	b.want(204, agentTok.Token, "DELETE", "/me/mutes/"+door, nil, nil)

	// Verify MCP exposes notifications/mutes but NOT setPresence/deletePresence.
	session, err := b.mcp(agentTok.Token)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := session.ListTools(t.Context(), nil)
	session.Close()
	if err != nil {
		t.Fatal(err)
	}
	toolNames := map[string]bool{}
	for _, tl := range tools.Tools {
		toolNames[tl.Name] = true
	}
	for _, want := range []string{"getNotifications", "updateNotifications", "muteCamera", "unmuteCamera"} {
		if !toolNames[want] {
			t.Errorf("MCP missing tool %s", want)
		}
	}
	for _, forbidden := range []string{"setPresence", "deletePresence"} {
		if toolNames[forbidden] {
			t.Errorf("MCP must not expose %s", forbidden)
		}
	}
	// Quick MCP muteCamera call works end-to-end.
	session, err = b.mcp(agentTok.Token)
	if err != nil {
		t.Fatal(err)
	}
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "muteCamera", Arguments: object{"id": door, "minutes": 10}})
	session.Close()
	if err != nil || res.IsError {
		t.Fatalf("MCP muteCamera failed: err=%v res=%+v", err, res)
	}

	// Verify /changes:
	// - NEVER contains coordinates (37.421999, -122.084057)
	// - NEVER contains presence or mute mutations
	// - NEVER shows bob's notification prefs to owner (and owner cannot undo bob's notification change)
	changesText := b.want(200, owner, "GET", "/changes", nil, nil)
	for _, secret := range []string{"37.421999", "-122.084057", "setPresence", "deletePresence", "muteCamera", "unmuteCamera"} {
		if strings.Contains(changesText, secret) {
			t.Fatalf("/changes leaked %q: %s", secret, changesText)
		}
	}
	var history struct {
		Changes []struct {
			ID        string `json:"id"`
			Operation string `json:"operation"`
			TargetID  string `json:"target_id"`
			Before    any    `json:"before"`
			After     any    `json:"after"`
			CanUndo   bool   `json:"can_undo"`
		} `json:"changes"`
	}
	if err := json.Unmarshal([]byte(changesText), &history); err != nil {
		t.Fatal(err)
	}
	for _, c := range history.Changes {
		if c.Operation == "updateNotifications" && c.TargetID == bobUser.ID {
			if c.Before != nil || c.After != nil || c.CanUndo {
				t.Fatalf("owner saw bob's notification change in /changes: %+v", c)
			}
			b.want(409, owner, "POST", "/changes/"+c.ID+"/undo", nil, nil)
		}
	}

	// Verify logs NEVER contain coordinates or presence details.
	logMu.Lock()
	logs := logBuf.String()
	logMu.Unlock()
	for _, leak := range []string{"37.421999", "-122.084057", "somebody_home", "phone_state"} {
		if strings.Contains(logs, leak) {
			t.Fatalf("logs leaked %q:\n%s", leak, logs)
		}
	}

	// Cleanup checks:
	// 1. Deleting camera removes its mutes.
	b.want(204, owner, "DELETE", "/cameras/"+yard, nil, nil)
	b.want(200, bob.Token, "GET", "/me/notifications", nil, &bobNotif)
	if len(bobNotif.Mutes) != 0 {
		t.Fatalf("camera delete left mute behind: %+v", bobNotif.Mutes)
	}
	// 2. Deleting user removes their notifications object, presence, and mutes.
	b.want(200, bob.Token, "PUT", "/me/presence", object{"state": "home", "source": "app", "at": now.Format(time.RFC3339)}, nil)
	b.want(200, bob.Token, "PUT", "/me/mutes/"+door, object{"minutes": 30}, nil)
	b.want(204, owner, "DELETE", "/users/"+bobUser.ID, nil, nil)
	var bobPrefs model.NotificationPrefs
	if err := b.db.Get(t.Context(), store.Notifications, bobUser.ID, &bobPrefs); err != store.ErrNotFound {
		t.Fatalf("bob notifications survived user delete: %v", err)
	}
	if _, err := b.db.Presence(t.Context(), bobUser.ID); err != store.ErrNotFound {
		t.Fatalf("bob presence survived user delete: %v", err)
	}
	if mutes, err := b.db.Mutes(t.Context(), bobUser.ID, now); err != nil || len(mutes) != 0 {
		t.Fatalf("bob mutes survived user delete: %+v %v", mutes, err)
	}
	// 3. Logout removes phone's presence row.
	b.want(204, guest.Token, "POST", "/logout", nil, nil)
	if _, err := b.db.Presence(t.Context(), guestUser.ID); err != store.ErrNotFound {
		t.Fatalf("guest presence survived logout: %v", err)
	}
	// 4. Expired mutes are pruned cleanly on GET /me/notifications.
	b.want(200, owner, "PUT", "/me/mutes/"+door, object{"minutes": 5}, nil)
	now = now.Add(6 * time.Minute)
	b.want(200, owner, "GET", "/me/notifications", nil, &ownerNotif)
	if len(ownerNotif.Mutes) != 0 {
		t.Fatalf("expired mute was not pruned: %+v", ownerNotif.Mutes)
	}
	// 5. Token deletion via DELETE /tokens/{id} deletes matching presence row.
	var tokens []struct {
		ID    string `json:"id"`
		Agent bool   `json:"agent"`
	}
	b.want(200, owner, "GET", "/tokens", nil, &tokens)
	ownerUID := ownerID(b, owner)
	extraPhone := b.pairUser(owner, ownerUID, "extra-phone")
	b.want(200, extraPhone.Token, "PUT", "/me/presence", object{"state": "home", "source": "app", "at": now.Format(time.RFC3339)}, nil)
	b.want(204, owner, "DELETE", "/tokens/"+extraPhone.ID, nil, nil)
	if _, err := b.db.Presence(t.Context(), ownerUID); err != store.ErrNotFound {
		t.Fatalf("presence survived DELETE /tokens/{id}: %v", err)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
