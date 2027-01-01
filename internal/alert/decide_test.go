package alert

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

func TestDecideTable(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2027, 6, 15, 14, 0, 0, 0, ny)   // 14:00 EDT (daytime)
	night := time.Date(2027, 6, 15, 23, 30, 0, 0, ny) // 23:30 EDT (night)
	nightDefault := &model.NightWindow{From: "23:00", To: "06:00"}

	alice := model.User{ID: "alice", Username: "alice", Role: "admin"}
	bob := model.User{ID: "bob", Username: "bob", Role: "viewer"}
	guest := model.User{ID: "guest", Username: "guest", Role: "viewer", CameraIDs: []string{"door"}}
	personEvt := model.Event{ID: "e1", CameraID: "door", Label: "person"}

	aliceHome := store.Presence{UserID: "alice", TokenID: "tok-a", State: "home", SeenAt: day.Add(-time.Hour)}
	bobHome := store.Presence{UserID: "bob", TokenID: "tok-b", State: "home", SeenAt: day.Add(-time.Hour)}
	bobAway := store.Presence{UserID: "bob", TokenID: "tok-b", State: "away", SeenAt: day.Add(-time.Hour)}
	aliceStale := store.Presence{UserID: "alice", TokenID: "tok-a", State: "home", SeenAt: day.Add(-13 * time.Hour)}

	cases := []struct {
		name           string
		in             DecideInput
		wantDelivery   Delivery
		wantQuietIfHm  bool
		wantChallenges []string
	}{
		{
			name: "row 1: rule test skips mutes, night, home",
			in: DecideInput{
				Now: day, Location: ny, Event: personEvt, User: bob, IsTest: true,
				Prefs:       model.NotificationPrefs{QuietWhenHome: true, Night: nightDefault},
				Muted:       true,
				OwnPresence: &bobAway,
				OtherHome:   []store.Presence{aliceHome},
			},
			wantDelivery:  DeliveryLoud,
			wantQuietIfHm: false,
		},
		{
			name: "row 2: system alert camera_offline is active, never time-sensitive",
			in: DecideInput{
				Now: day, Location: ny, Event: model.Event{ID: "e2", CameraID: "door", Label: "camera_offline"}, User: alice,
				Prefs: model.NotificationPrefs{QuietWhenHome: true, Night: nightDefault},
				Muted: true, OwnPresence: &aliceHome,
			},
			wantDelivery:  DeliveryActive,
			wantQuietIfHm: false,
		},
		{
			name: "row 2: system alert disk test is still active, never time-sensitive",
			in: DecideInput{
				Now: day, Location: ny, Event: model.Event{ID: "e3", Label: "disk"}, User: alice, IsTest: true,
			},
			wantDelivery:  DeliveryActive,
			wantQuietIfHm: false,
		},
		{
			name: "row 2: system alert archive is active",
			in: DecideInput{
				Now: day, Location: ny, Event: model.Event{ID: "e4", Label: "archive"}, User: alice,
				Muted: true,
			},
			wantDelivery:  DeliveryActive,
			wantQuietIfHm: false,
		},
		{
			name: "store/lookup error fails safe to loud",
			in: DecideInput{
				Now: day, Location: ny, Event: personEvt, User: bob,
				LookupErr: errors.New("sqlite busy"),
				Prefs:     model.NotificationPrefs{QuietWhenHome: true, Night: nightDefault},
				Muted:     true,
				OtherHome: []store.Presence{aliceHome},
			},
			wantDelivery:  DeliveryLoud,
			wantQuietIfHm: false,
		},
		{
			name: "row 3: muted camera is quiet even at night",
			in: DecideInput{
				Now: night, Location: ny, Event: personEvt, User: bob,
				Prefs: model.NotificationPrefs{QuietWhenHome: false, Night: nightDefault},
				Muted: true,
			},
			wantDelivery:  DeliveryQuiet,
			wantQuietIfHm: false,
		},
		{
			name: "row 4: night is loud with no home check and no quiet_if_home",
			in: DecideInput{
				Now: night, Location: ny, Event: personEvt, User: bob,
				Prefs:       model.NotificationPrefs{QuietWhenHome: true, Night: nightDefault},
				OwnPresence: &bobAway,
				OtherHome:   []store.Presence{aliceHome},
			},
			wantDelivery:  DeliveryLoud,
			wantQuietIfHm: false,
		},
		{
			name: "row 4: night=null disables night override so other home quiets",
			in: DecideInput{
				Now: night, Location: ny, Event: personEvt, User: bob,
				Prefs:       model.NotificationPrefs{QuietWhenHome: true, Night: nil},
				OwnPresence: &bobAway,
				OtherHome:   []store.Presence{aliceHome},
			},
			wantDelivery:   DeliveryQuiet,
			wantQuietIfHm:  false,
			wantChallenges: []string{"alice"},
		},
		{
			name: "row 5a: own trusted home checked FIRST (even when another user is also trusted home)",
			in: DecideInput{
				Now: day, Location: ny, Event: personEvt, User: alice,
				Prefs:       model.NotificationPrefs{QuietWhenHome: true, Night: nightDefault},
				OwnPresence: &aliceHome,
				OtherHome:   []store.Presence{aliceHome, bobHome},
			},
			wantDelivery:  DeliveryLoud,
			wantQuietIfHm: true,
		},
		{
			name: "row 5b: away user quieted by another unrestricted household user + challenge started",
			in: DecideInput{
				Now: day, Location: ny, Event: personEvt, User: bob,
				Prefs:       model.NotificationPrefs{QuietWhenHome: true, Night: nightDefault},
				OwnPresence: &bobAway,
				OtherHome:   []store.Presence{aliceHome},
			},
			wantDelivery:   DeliveryQuiet,
			wantQuietIfHm:  false,
			wantChallenges: []string{"alice"},
		},
		{
			name: "row 5b: restricted user (camera_ids != null) NOT quieted by household member",
			in: DecideInput{
				Now: day, Location: ny, Event: personEvt, User: guest,
				Prefs:     model.NotificationPrefs{QuietWhenHome: true, Night: nightDefault},
				OtherHome: []store.Presence{aliceHome},
			},
			wantDelivery:  DeliveryLoud,
			wantQuietIfHm: true,
		},
		{
			name: "row 5c: nobody trusted home -> loud + quiet_if_home (missed geofence entry can prove LAN)",
			in: DecideInput{
				Now: day, Location: ny, Event: personEvt, User: bob,
				Prefs:       model.NotificationPrefs{QuietWhenHome: true, Night: nightDefault},
				OwnPresence: &bobAway,
				OtherHome:   []store.Presence{aliceStale},
			},
			wantDelivery:  DeliveryLoud,
			wantQuietIfHm: true,
		},
		{
			name: "row 6: quiet_when_home off -> loud, no quiet_if_home",
			in: DecideInput{
				Now: day, Location: ny, Event: personEvt, User: alice,
				Prefs:       model.NotificationPrefs{QuietWhenHome: false, Night: nightDefault},
				OwnPresence: &aliceHome,
				OtherHome:   []store.Presence{bobHome},
			},
			wantDelivery:  DeliveryLoud,
			wantQuietIfHm: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Decide(tc.in)
			if got.Delivery != tc.wantDelivery || got.QuietIfHome != tc.wantQuietIfHm {
				t.Fatalf("got (%s, quiet_if_home=%v), want (%s, quiet_if_home=%v)",
					got.Delivery, got.QuietIfHome, tc.wantDelivery, tc.wantQuietIfHm)
			}
			if len(got.ChallengeUsers) != len(tc.wantChallenges) {
				t.Fatalf("challenges=%+v, want %v", got.ChallengeUsers, tc.wantChallenges)
			}
			for i, uid := range tc.wantChallenges {
				if got.ChallengeUsers[i].UserID != uid {
					t.Fatalf("challenge[%d]=%q, want %q", i, got.ChallengeUsers[i].UserID, uid)
				}
			}
		})
	}
}

func TestNightWindowDSTTransitions(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	alice := model.User{ID: "alice", Username: "alice", Role: "admin"}
	bobHome := store.Presence{UserID: "bob", TokenID: "tok-b", State: "home"}
	evt := model.Event{ID: "e1", CameraID: "door", Label: "person"}

	// In America/New_York in 2027:
	// - Spring forward: Sunday 2027-03-14 02:00 EST -> 03:00 EDT (UTC-5 -> UTC-4)
	// - Fall back:      Sunday 2027-11-07 02:00 EDT -> 01:00 EST (UTC-4 -> UTC-5)
	cases := []struct {
		name      string
		window    *model.NightWindow
		instant   time.Time
		wantNight bool
	}{
		// Spring forward with default 23:00-06:00
		{"spring pre-night 22:59 EST", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 3, 13, 22, 59, 59, 0, ny), false},
		{"spring start 23:00 EST", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 3, 13, 23, 0, 0, 0, ny), true},
		{"spring before jump 01:59 EST", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 3, 14, 1, 59, 59, 0, ny), true},
		{"spring right after jump 03:00 EDT", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 3, 14, 1, 59, 59, 0, ny).Add(time.Second), true},
		{"spring 05:59 EDT", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 3, 14, 5, 59, 59, 0, ny), true},
		{"spring end 06:00 EDT", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 3, 14, 6, 0, 0, 0, ny), false},
		// Spring forward with boundary inside the skipped 02:00-03:00 hour
		{"spring skipped-end 01:59 EST", &model.NightWindow{From: "23:00", To: "02:30"}, time.Date(2027, 3, 14, 1, 59, 59, 0, ny), true},
		{"spring skipped-end 03:00 EDT", &model.NightWindow{From: "23:00", To: "02:30"}, time.Date(2027, 3, 14, 1, 59, 59, 0, ny).Add(time.Second), false},
		{"spring skipped-start 01:59 EST", &model.NightWindow{From: "02:30", To: "06:00"}, time.Date(2027, 3, 14, 1, 59, 59, 0, ny), false},
		{"spring skipped-start 03:00 EDT", &model.NightWindow{From: "02:30", To: "06:00"}, time.Date(2027, 3, 14, 1, 59, 59, 0, ny).Add(time.Second), true},
		// Fall back with default 23:00-06:00 (construct exact UTC instants for both 01:30 EDT and 01:30 EST)
		{"fall pre-night 22:59 EDT", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 11, 6, 22, 59, 59, 0, ny), false},
		{"fall start 23:00 EDT", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 11, 6, 23, 0, 0, 0, ny), true},
		{"fall first 01:30 EDT", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 11, 7, 5, 30, 0, 0, time.UTC), true},
		{"fall second 01:30 EST", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 11, 7, 6, 30, 0, 0, time.UTC), true},
		{"fall 05:59 EST", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 11, 7, 5, 59, 59, 0, ny), true},
		{"fall end 06:00 EST", &model.NightWindow{From: "23:00", To: "06:00"}, time.Date(2027, 11, 7, 6, 0, 0, 0, ny), false},
		// Fall back with boundary inside the repeated 01:00-02:00 hour
		{"fall repeated 01:15 EDT", &model.NightWindow{From: "01:30", To: "06:00"}, time.Date(2027, 11, 7, 5, 15, 0, 0, time.UTC), false},
		{"fall repeated 01:45 EDT", &model.NightWindow{From: "01:30", To: "06:00"}, time.Date(2027, 11, 7, 5, 45, 0, 0, time.UTC), true},
		{"fall repeated 01:15 EST", &model.NightWindow{From: "01:30", To: "06:00"}, time.Date(2027, 11, 7, 6, 15, 0, 0, time.UTC), false},
		{"fall repeated 01:45 EST", &model.NightWindow{From: "01:30", To: "06:00"}, time.Date(2027, 11, 7, 6, 45, 0, 0, time.UTC), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := bobHome
			home.SeenAt = tc.instant.Add(-10 * time.Minute)
			dec := Decide(DecideInput{
				Now:       tc.instant,
				Location:  ny,
				Event:     evt,
				User:      alice,
				Prefs:     model.NotificationPrefs{QuietWhenHome: true, Night: tc.window},
				OtherHome: []store.Presence{home},
			})
			wantDelivery := DeliveryQuiet
			if tc.wantNight {
				wantDelivery = DeliveryLoud
			}
			if dec.Delivery != wantDelivery {
				t.Fatalf("at %s (%s): got %s, want %s (wantNight=%v)",
					tc.instant.Format(time.RFC3339), tc.instant.In(ny).Format(time.RFC3339), dec.Delivery, wantDelivery, tc.wantNight)
			}
		})
	}
}

func TestPresenceTrustChallengeAndExpiry(t *testing.T) {
	tracker := NewPresenceTracker()
	t0 := time.Date(2027, 6, 15, 12, 0, 0, 0, time.UTC)
	alice := store.Presence{UserID: "alice", TokenID: "tok-a", State: "home", SeenAt: t0}

	// Trusted within 12 h window.
	if !tracker.IsTrustedHome(alice, t0.Add(11*time.Hour+59*time.Minute)) {
		t.Fatal("expected trusted within 12h")
	}
	// Untrusted at/after 12 h.
	if tracker.IsTrustedHome(alice, t0.Add(12*time.Hour)) {
		t.Fatal("expected expired at 12h")
	}

	// Start 30 s LAN-proof challenge at t0 + 1m.
	cStart := t0.Add(time.Minute)
	tracker.StartChallenge("alice", "tok-a", cStart)
	// Still trusted at +29s.
	if !tracker.IsTrustedHome(alice, cStart.Add(29*time.Second)) {
		t.Fatal("expected still trusted during 30s grace window")
	}
	// Starting another challenge at +15s must NOT extend the original deadline.
	tracker.StartChallenge("alice", "tok-a", cStart.Add(15*time.Second))
	// Untrusted at +30s without LAN proof.
	if tracker.IsTrustedHome(alice, cStart.Add(30*time.Second)) {
		t.Fatal("expected untrusted after 30s without LAN proof")
	}
	// A duplicate fence report does NOT bypass the failed LAN-proof challenge.
	tracker.OnPresenceUpdate("alice", "tok-a", "home", "home", "fence", cStart.Add(35*time.Second))
	if tracker.IsTrustedHome(alice, cStart.Add(35*time.Second)) {
		t.Fatal("duplicate fence report must not clear failed LAN-proof challenge")
	}
	// Fresh LAN proof clears the challenge and refreshes trust.
	tFresh := cStart.Add(40 * time.Second)
	alice.SeenAt = tFresh
	tracker.OnPresenceUpdate("alice", "tok-a", "home", "home", "lan", tFresh)
	if !tracker.IsTrustedHome(alice, tFresh.Add(time.Minute)) {
		t.Fatal("fresh LAN proof should restore trust")
	}
}

func TestBackoffScheduleAndResets(t *testing.T) {
	bk := NewBackoff()
	t0 := time.Date(2027, 6, 15, 12, 0, 0, 0, time.UTC)
	kPerson := BackoffKey{UserID: "alice", CameraID: "door", IsPerson: true}
	kCar := BackoffKey{UserID: "alice", CameraID: "door", IsPerson: false}
	kOtherUser := BackoffKey{UserID: "bob", CameraID: "door", IsPerson: true}

	// Schedule: buzz at 0, 5, 15, 30, 45, 60 minutes; quiet in between.
	buzzAt := map[int]bool{0: true, 5: true, 15: true, 30: true, 45: true, 60: true}
	for min := 0; min <= 60; min++ {
		loud, _, _ := bk.Allow(kPerson, t0.Add(time.Duration(min)*time.Minute))
		if loud != buzzAt[min] {
			t.Fatalf("minute %d: loud=%v, want %v", min, loud, buzzAt[min])
		}
	}

	// Different is_person / user keys are independent.
	if loud, _, _ := bk.Allow(kCar, t0.Add(time.Minute)); !loud {
		t.Fatal("non-person key should be independent of person key")
	}
	if loud, _, _ := bk.Allow(kOtherUser, t0.Add(time.Minute)); !loud {
		t.Fatal("other user key should be independent")
	}

	// 10-minute quiet reset: last event at 60m -> at 69m59s still in burst (quiet since < 75m),
	// then at 79m59s (10m after 69m59s) resets and buzzes loud, next buzz 5m later at 84m59s.
	if loud, _, _ := bk.Allow(kPerson, t0.Add(69*time.Minute+59*time.Second)); loud {
		t.Fatal("9m59s gap should not reset burst")
	}
	if loud, _, _ := bk.Allow(kPerson, t0.Add(79*time.Minute+59*time.Second)); !loud {
		t.Fatal("10m gap should reset burst and buzz loud")
	}
	if loud, _, _ := bk.Allow(kPerson, t0.Add(83*time.Minute)); loud {
		t.Fatal("within 5m of new burst start should be quiet")
	}
	if loud, _, _ := bk.Allow(kPerson, t0.Add(84*time.Minute+59*time.Second)); !loud {
		t.Fatal("5m after new burst start should buzz loud")
	}

	// Presence change reset clears only that user.
	// Give bob an active burst at 84m so bob is not past the 10m quiet window when we test at 85m.
	if loud, _, _ := bk.Allow(kOtherUser, t0.Add(84*time.Minute)); !loud {
		t.Fatal("bob should start a fresh burst at 84m")
	}
	bk.ResetUser("alice")
	if loud, _, _ := bk.Allow(kPerson, t0.Add(85*time.Minute)); !loud {
		t.Fatal("presence reset should make next event loud for alice")
	}
	if loud, _, _ := bk.Allow(kOtherUser, t0.Add(85*time.Minute)); loud {
		t.Fatal("ResetUser(alice) must not reset bob")
	}

	// Loud send failure resets so failed delivery never eats the buzz slot.
	kFail := BackoffKey{UserID: "alice", CameraID: "yard", IsPerson: true}
	loud, gen, _ := bk.Allow(kFail, t0)
	if !loud || gen == 0 {
		t.Fatal("expected initial buzz")
	}
	bk.OnLoudSendFailed(kFail, gen)
	if loud2, _, _ := bk.Allow(kFail, t0.Add(time.Minute)); !loud2 {
		t.Fatal("failed loud send should reset backoff so next event buzzes loud")
	}
}

type capturedPush struct {
	device     string
	priority   string
	expiration string
	collapseID string
	raw        map[string]any
	aps        map[string]any
}

type pushHarness struct {
	*Alerts
	db       *store.Store
	settings model.Settings
	clockMu  sync.Mutex
	clock    time.Time
	got      chan capturedPush
	failNext atomic.Bool
	tokens   map[string]string // userID -> tokenID
}

func newPushHarness(t *testing.T, start time.Time, users []model.User) *pushHarness {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "push.db"))
	if err != nil {
		t.Fatal(err)
	}
	who := access.New(db)
	by := store.Actor{Name: "test"}
	cam := model.NewCamera("door")
	cam.Name = "Front door"
	if err := db.Create(t.Context(), by, "x", store.Cameras, "door", cam); err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{}
	for i, u := range users {
		if err := db.Create(t.Context(), by, "x", store.Users, u.ID, u); err != nil {
			t.Fatal(err)
		}
		_, sess, err := who.NewToken(t.Context(), u, "phone", u.Role, false)
		if err != nil {
			t.Fatal(err)
		}
		tokens[u.ID] = sess.TokenID
		addr := strings.Repeat(strconv.Itoa(i+1), 64)
		if err := db.SetPush(t.Context(), store.Push{
			TokenID: sess.TokenID, Kind: "apns", Address: addr, Environment: "production",
		}); err != nil {
			t.Fatal(err)
		}
	}
	h := &pushHarness{
		db:       db,
		settings: model.NewSettings("House"),
		clock:    start,
		got:      make(chan capturedPush, 64),
		tokens:   tokens,
	}
	h.settings.Timezone = "UTC"
	h.settings.Push = makeTestPushSettings(t)

	apple := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		if h.failNext.Swap(false) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"reason":"InternalServerError"}`)
			return
		}
		var raw map[string]any
		if err := json.Unmarshal(bodyBytes, &raw); err != nil {
			t.Errorf("invalid APNs JSON: %v", err)
		}
		aps, _ := raw["aps"].(map[string]any)
		w.WriteHeader(http.StatusOK)
		h.got <- capturedPush{
			device:     strings.TrimPrefix(r.URL.Path, "/3/device/"),
			priority:   r.Header.Get("apns-priority"),
			expiration: r.Header.Get("apns-expiration"),
			collapseID: r.Header.Get("apns-collapse-id"),
			raw:        raw,
			aps:        aps,
		}
	}))
	t.Cleanup(apple.Close)

	h.Alerts = &Alerts{
		Store:    db,
		Access:   who,
		Settings: func(context.Context) (model.Settings, error) { return h.settings, nil },
		Profile:  func() string { return "" },
		Picture:  func(string) string { return "" },
		APNs:     apple.URL,
		Client:   apple.Client(),
		Now:      h.now,
	}
	h.Init()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; db.Close() })
	return h
}

func (h *pushHarness) now() time.Time {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	return h.clock
}

func (h *pushHarness) setNow(t time.Time) {
	h.clockMu.Lock()
	h.clock = t
	h.clockMu.Unlock()
}

func (h *pushHarness) setPrefs(t *testing.T, userID string, prefs model.NotificationPrefs) {
	t.Helper()
	if err := h.db.Edit(t.Context(), store.Actor{Name: userID}, "updateNotifications", store.Notifications, userID, func(json.RawMessage) (any, error) {
		return prefs, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (h *pushHarness) addRule(t *testing.T, name string, actions []model.Action, labels ...string) model.AlertRule {
	t.Helper()
	r := model.NewAlertRule(store.NewID())
	r.Name = name
	r.Labels = labels
	r.CooldownSeconds = 0
	r.Actions = actions
	if err := r.Check(); err != nil {
		t.Fatal(err)
	}
	if err := h.db.Create(t.Context(), store.Actor{Name: "test"}, "x", store.AlertRules, r.ID, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (h *pushHarness) nextPush(t *testing.T) capturedPush {
	t.Helper()
	select {
	case p := <-h.got:
		return p
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for APNs push")
		return capturedPush{}
	}
}

func TestAPNsHeadersAndPayloads(t *testing.T) {
	t0 := time.Date(2027, 6, 15, 14, 0, 0, 0, time.UTC)
	h := newPushHarness(t, t0, []model.User{
		{ID: "alice", Username: "alice", Role: "admin"},
	})
	h.addRule(t, "People", []model.Action{{Kind: "push"}}, "person")
	h.addRule(t, "Health", []model.Action{{Kind: "push"}}, "camera_offline", "disk", "archive")

	wantExp := strconv.FormatInt(t0.Add(time.Hour).Unix(), 10)

	// 1. Loud event (quiet_when_home off -> no quiet_if_home key).
	e1 := model.Event{ID: "evt-loud", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t0, Zones: []string{}}
	h.Add("started", e1)
	p := h.nextPush(t)
	if p.priority != "10" || p.expiration != wantExp || p.collapseID != "evt-loud" {
		t.Fatalf("loud headers: priority=%q exp=%q (want %q) collapse=%q", p.priority, p.expiration, wantExp, p.collapseID)
	}
	if p.aps["interruption-level"] != "time-sensitive" || p.aps["sound"] != "default" {
		t.Fatalf("loud aps: %+v", p.aps)
	}
	if _, has := p.raw["quiet_if_home"]; has {
		t.Fatalf("loud without quiet_when_home must omit quiet_if_home: %+v", p.raw)
	}

	// 2. Quiet event (backed off 1 min later -> passive, no sound key, priority 5, exp 0, collapse quiet-door, no quiet_if_home).
	h.setNow(t0.Add(time.Minute))
	e2 := model.Event{ID: "evt-quiet", CameraID: "door", Label: "person", Score: 0.9, StartedAt: h.now(), Zones: []string{}}
	h.Add("started", e2)
	p = h.nextPush(t)
	if p.priority != "5" || p.expiration != "0" || p.collapseID != "quiet-door" {
		t.Fatalf("quiet headers: priority=%q exp=%q collapse=%q", p.priority, p.expiration, p.collapseID)
	}
	if p.aps["interruption-level"] != "passive" {
		t.Fatalf("quiet interruption-level: %+v", p.aps)
	}
	if _, hasSound := p.aps["sound"]; hasSound {
		t.Fatalf("quiet push must NOT have sound key in aps: %+v", p.aps)
	}
	if _, hasQIH := p.raw["quiet_if_home"]; hasQIH {
		t.Fatalf("quiet push must NOT have quiet_if_home: %+v", p.raw)
	}

	// 3. Loud event with quiet_when_home on -> includes quiet_if_home: true.
	h.setPrefs(t, "alice", model.NotificationPrefs{QuietWhenHome: true, Night: &model.NightWindow{From: "23:00", To: "06:00"}})
	h.setNow(t0.Add(15 * time.Minute)) // past 10m quiet reset -> loud buzz
	wantExp3 := strconv.FormatInt(h.now().Add(time.Hour).Unix(), 10)
	e3 := model.Event{ID: "evt-qih", CameraID: "door", Label: "person", Score: 0.9, StartedAt: h.now(), Zones: []string{}}
	h.Add("started", e3)
	p = h.nextPush(t)
	if p.priority != "10" || p.expiration != wantExp3 || p.collapseID != "evt-qih" {
		t.Fatalf("loud+qih headers: priority=%q exp=%q collapse=%q", p.priority, p.expiration, p.collapseID)
	}
	if p.aps["interruption-level"] != "time-sensitive" || p.aps["sound"] != "default" || p.raw["quiet_if_home"] != true {
		t.Fatalf("loud+qih body: %+v", p.raw)
	}

	// 4. Muted camera -> quiet headers/payload with no sound and no quiet_if_home.
	if err := h.db.SetMute(t.Context(), "alice", "door", h.now().Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.setNow(t0.Add(30 * time.Minute))
	e4 := model.Event{ID: "evt-muted", CameraID: "door", Label: "person", Score: 0.9, StartedAt: h.now(), Zones: []string{}}
	h.Add("started", e4)
	p = h.nextPush(t)
	if p.priority != "5" || p.expiration != "0" || p.collapseID != "quiet-door" || p.aps["interruption-level"] != "passive" {
		t.Fatalf("muted push: %+v", p)
	}
	if _, hasSound := p.aps["sound"]; hasSound {
		t.Fatalf("muted push must omit sound: %+v", p.aps)
	}
	if _, hasQIH := p.raw["quiet_if_home"]; hasQIH {
		t.Fatalf("muted push must omit quiet_if_home: %+v", p.raw)
	}

	// 5. System alerts (camera_offline, disk, archive) -> active + sound + priority 10, never time-sensitive, even while muted!
	wantExpSys := strconv.FormatInt(h.now().Add(time.Hour).Unix(), 10)
	for _, label := range Problems {
		eSys := model.Event{ID: "sys-" + label, CameraID: "door", Label: label, StartedAt: h.now(), Zones: []string{}}
		h.Add("started", eSys)
		p = h.nextPush(t)
		if p.priority != "10" || p.expiration != wantExpSys || p.collapseID != "sys-"+label {
			t.Fatalf("system %s headers: priority=%q exp=%q collapse=%q", label, p.priority, p.expiration, p.collapseID)
		}
		if p.aps["interruption-level"] != "active" || p.aps["sound"] != "default" {
			t.Fatalf("system %s aps: %+v", label, p.aps)
		}
		if _, hasQIH := p.raw["quiet_if_home"]; hasQIH {
			t.Fatalf("system %s must omit quiet_if_home: %+v", label, p.raw)
		}
	}
}

func TestTwoStaleHomeClaimsAndChallengeEndToEnd(t *testing.T) {
	t0 := time.Date(2027, 6, 15, 14, 0, 0, 0, time.UTC)
	h := newPushHarness(t, t0, []model.User{
		{ID: "alice", Username: "alice", Role: "admin"},
		{ID: "bob", Username: "bob", Role: "viewer"},
	})
	h.addRule(t, "People", []model.Action{{Kind: "push"}}, "person")
	prefs := model.NotificationPrefs{QuietWhenHome: true, Night: &model.NightWindow{From: "23:00", To: "06:00"}}
	h.setPrefs(t, "alice", prefs)
	h.setPrefs(t, "bob", prefs)

	aliceAddr := strings.Repeat("1", 64)
	bobAddr := strings.Repeat("2", 64)

	// 1. Two stale home claims: BOTH still get loud + quiet_if_home (neither silences the other!).
	if _, _, _, err := h.db.PutPresence(t.Context(), "alice", h.tokens["alice"], "home", "fence", t0.Add(-2*time.Hour), t0.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := h.db.PutPresence(t.Context(), "bob", h.tokens["bob"], "home", "fence", t0.Add(-2*time.Hour), t0.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.Add("started", model.Event{ID: "e-both-stale", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t0, Zones: []string{}})
	got := map[string]capturedPush{}
	for range 2 {
		p := h.nextPush(t)
		got[p.device] = p
	}
	for name, addr := range map[string]string{"alice": aliceAddr, "bob": bobAddr} {
		p := got[addr]
		if p.aps["interruption-level"] != "time-sensitive" || p.raw["quiet_if_home"] != true {
			t.Fatalf("%s with two stale home claims: got %+v, want time-sensitive + quiet_if_home", name, p)
		}
	}

	// 2. Bob leaves (away) -> Bob's backoff resets. Alice still has home claim (last seen 2h ago).
	t1 := t0.Add(20 * time.Minute) // past 10m reset for Alice too
	h.setNow(t1)
	if _, prev, _, err := h.db.PutPresence(t.Context(), "bob", h.tokens["bob"], "away", "fence", t1, t1); err != nil {
		t.Fatal(err)
	} else {
		h.OnPresenceUpdate("bob", h.tokens["bob"], prev, "away", "fence", t1)
	}

	// At t1: Event -> Alice gets loud + quiet_if_home; Bob gets quiet AND starts 30s challenge on Alice.
	h.Add("started", model.Event{ID: "e-challenge-1", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t1, Zones: []string{}})
	got = map[string]capturedPush{}
	for range 2 {
		p := h.nextPush(t)
		got[p.device] = p
	}
	if got[aliceAddr].aps["interruption-level"] != "time-sensitive" || got[aliceAddr].raw["quiet_if_home"] != true {
		t.Fatalf("alice should get loud+quiet_if_home: %+v", got[aliceAddr])
	}
	if got[bobAddr].aps["interruption-level"] != "passive" {
		t.Fatalf("bob should be quieted by alice's home claim: %+v", got[bobAddr])
	}

	// At t1 + 15s (within 30s grace): Bob is still quiet.
	t2 := t1.Add(15 * time.Second)
	h.setNow(t2)
	h.Add("started", model.Event{ID: "e-challenge-2", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t2, Zones: []string{}})
	got = map[string]capturedPush{}
	for range 2 {
		p := h.nextPush(t)
		got[p.device] = p
	}
	if got[bobAddr].aps["interruption-level"] != "passive" {
		t.Fatalf("bob at +15s should still be quiet: %+v", got[bobAddr])
	}

	// At t1 + 31s (past 30s without LAN proof): Alice loses trust -> Bob gets LOUD immediately!
	t3 := t1.Add(31 * time.Second)
	h.setNow(t3)
	h.Add("started", model.Event{ID: "e-challenge-3", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t3, Zones: []string{}})
	got = map[string]capturedPush{}
	for range 2 {
		p := h.nextPush(t)
		got[p.device] = p
	}
	if got[bobAddr].aps["interruption-level"] != "time-sensitive" || got[bobAddr].raw["quiet_if_home"] != true {
		t.Fatalf("bob after 30s missed LAN proof should get loud+quiet_if_home: %+v", got[bobAddr])
	}

	// At t1 + 40s: Alice sends fresh LAN proof -> challenge cleared and trust restored -> Bob is quiet again!
	t4 := t1.Add(40 * time.Second)
	h.setNow(t4)
	if _, prev, _, err := h.db.PutPresence(t.Context(), "alice", h.tokens["alice"], "home", "lan", t4, t4); err != nil {
		t.Fatal(err)
	} else {
		h.OnPresenceUpdate("alice", h.tokens["alice"], prev, "home", "lan", t4)
	}
	h.Add("started", model.Event{ID: "e-challenge-4", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t4, Zones: []string{}})
	got = map[string]capturedPush{}
	for range 2 {
		p := h.nextPush(t)
		got[p.device] = p
	}
	if got[bobAddr].aps["interruption-level"] != "passive" {
		t.Fatalf("bob after alice's fresh LAN proof should be quiet again: %+v", got[bobAddr])
	}

	// At t4 + 12h: Alice's trust expires -> Bob gets LOUD!
	t5 := t4.Add(12 * time.Hour)
	h.setNow(t5)
	h.Add("started", model.Event{ID: "e-expired-12h", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t5, Zones: []string{}})
	got = map[string]capturedPush{}
	for range 2 {
		p := h.nextPush(t)
		got[p.device] = p
	}
	if got[bobAddr].aps["interruption-level"] != "time-sensitive" {
		t.Fatalf("bob after 12h expiry should get loud: %+v", got[bobAddr])
	}

	// Verify Alice truly home proving LAN during a burst is NOT falsely challenged while backed off:
	// t6: Alice proves LAN, Event A -> Alice loud+quiet_if_home, Bob quiet.
	// t6+1s: Alice's NSE proves LAN -> challenge cleared.
	// t6+35s: Event B -> Alice backed off (passive), Bob quiet (must NOT start unanswerable challenge on Alice).
	// t6+75s: Event C (40s after Event B) -> Bob MUST STILL be quiet!
	t6 := t5.Add(30 * time.Minute)
	h.setNow(t6)
	if _, prev, _, err := h.db.PutPresence(t.Context(), "alice", h.tokens["alice"], "home", "lan", t6, t6); err != nil {
		t.Fatal(err)
	} else {
		h.OnPresenceUpdate("alice", h.tokens["alice"], prev, "home", "lan", t6)
	}
	h.Add("started", model.Event{ID: "e-lan-burst-1", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t6, Zones: []string{}})
	for range 2 {
		h.nextPush(t)
	}
	// Alice's NSE answers LAN proof at t6 + 1s.
	t6Lan := t6.Add(time.Second)
	h.setNow(t6Lan)
	if _, prev, _, err := h.db.PutPresence(t.Context(), "alice", h.tokens["alice"], "home", "lan", t6Lan, t6Lan); err != nil {
		t.Fatal(err)
	} else {
		h.OnPresenceUpdate("alice", h.tokens["alice"], prev, "home", "lan", t6Lan)
	}
	// Event at t6 + 35s: Alice is backed off (quiet), Bob is quiet.
	t6Mid := t6.Add(35 * time.Second)
	h.setNow(t6Mid)
	h.Add("started", model.Event{ID: "e-lan-burst-2", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t6Mid, Zones: []string{}})
	got = map[string]capturedPush{}
	for range 2 {
		p := h.nextPush(t)
		got[p.device] = p
	}
	if got[aliceAddr].aps["interruption-level"] != "passive" || got[bobAddr].aps["interruption-level"] != "passive" {
		t.Fatalf("at t6+35s expected both quiet: alice=%+v bob=%+v", got[aliceAddr], got[bobAddr])
	}
	// Event at t6 + 75s (40s later): Bob must STILL be quiet!
	t6Later := t6.Add(75 * time.Second)
	h.setNow(t6Later)
	h.Add("started", model.Event{ID: "e-lan-burst-3", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t6Later, Zones: []string{}})
	got = map[string]capturedPush{}
	for range 2 {
		p := h.nextPush(t)
		got[p.device] = p
	}
	if got[bobAddr].aps["interruption-level"] != "passive" {
		t.Fatalf("bob should remain quiet while alice is truly home and backed off: %+v", got[bobAddr])
	}
}

func TestStoreLookupErrorFailsSafeToLoudEndToEnd(t *testing.T) {
	t0 := time.Date(2027, 6, 15, 14, 0, 0, 0, time.UTC)
	h := newPushHarness(t, t0, []model.User{
		{ID: "alice", Username: "alice", Role: "admin"},
	})
	h.addRule(t, "People", []model.Action{{Kind: "push"}}, "person")
	// Mute door, then inject a bad notification prefs type so unmarshaling store.Notifications returns an error.
	if err := h.db.SetMute(t.Context(), "alice", "door", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := h.db.Edit(t.Context(), store.Actor{Name: "test"}, "x", store.Notifications, "alice", func(json.RawMessage) (any, error) {
		return map[string]any{"quiet_when_home": "not-a-bool"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	h.Add("started", model.Event{ID: "e-err", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t0, Zones: []string{}})
	p := h.nextPush(t)
	if p.aps["interruption-level"] != "time-sensitive" || p.aps["sound"] != "default" {
		t.Fatalf("store lookup error must fail safe to loud even when muted: %+v", p)
	}
}

func TestBackoffSendFailurePresenceResetAndTwoMatchingRules(t *testing.T) {
	t0 := time.Date(2027, 6, 15, 14, 0, 0, 0, time.UTC)
	h := newPushHarness(t, t0, []model.User{
		{ID: "alice", Username: "alice", Role: "admin"},
	})

	// Two matching rules on the same event: each also has a webhook to confirm non-push actions still fire independently.
	var hookCalls atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hookCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer hook.Close()

	h.addRule(t, "Rule 1", []model.Action{{Kind: "push"}, {Kind: "webhook", URL: hook.URL, Method: "POST"}}, "person")
	h.addRule(t, "Rule 2", []model.Action{{Kind: "push"}, {Kind: "webhook", URL: hook.URL, Method: "POST"}}, "person")

	// 1. Two matching rules on ONE event -> decided ONCE, exactly ONE push, both webhooks still fire!
	e1 := model.Event{ID: "e-dup", CameraID: "door", Label: "person", Score: 0.9, StartedAt: t0, Zones: []string{}}
	h.Add("started", e1)
	p := h.nextPush(t)
	if p.aps["interruption-level"] != "time-sensitive" {
		t.Fatalf("first event should be loud: %+v", p)
	}
	// Verify no duplicate push arrives from the second rule.
	select {
	case extra := <-h.got:
		t.Fatalf("two matching rules sent duplicate push: %+v", extra)
	case <-time.After(150 * time.Millisecond):
	}
	deadline := time.Now().Add(2 * time.Second)
	for hookCalls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("expected 2 webhook calls from 2 matching rules, got %d", hookCalls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Also verify "updated" on the same event ID does not send another push.
	h.Add("updated", e1)
	select {
	case extra := <-h.got:
		t.Fatalf("updated event sent duplicate push: %+v", extra)
	case <-time.After(150 * time.Millisecond):
	}

	// 2. Backoff schedule through full Alerts pipeline: 1m quiet, 5m loud, 15m loud, 30m loud, 45m loud.
	for _, step := range []struct {
		min  int
		want string
	}{
		{1, "passive"},
		{4, "passive"},
		{5, "time-sensitive"},
		{10, "passive"},
		{15, "time-sensitive"},
		{22, "passive"},
		{30, "time-sensitive"},
		{37, "passive"},
		{45, "time-sensitive"},
	} {
		at := t0.Add(time.Duration(step.min) * time.Minute)
		h.setNow(at)
		h.Add("started", model.Event{ID: store.NewID(), CameraID: "door", Label: "person", Score: 0.9, StartedAt: at, Zones: []string{}})
		p := h.nextPush(t)
		if p.aps["interruption-level"] != step.want {
			t.Fatalf("at +%dm: got %v, want %v", step.min, p.aps["interruption-level"], step.want)
		}
	}

	// 3. Presence-change reset: at +46m would be quiet, but presence change resets backoff -> loud!
	tReset := t0.Add(46 * time.Minute)
	h.setNow(tReset)
	h.OnPresenceUpdate("alice", h.tokens["alice"], "home", "away", "fence", tReset)
	h.Add("started", model.Event{ID: store.NewID(), CameraID: "door", Label: "person", Score: 0.9, StartedAt: tReset, Zones: []string{}})
	if p := h.nextPush(t); p.aps["interruption-level"] != "time-sensitive" {
		t.Fatalf("after presence change should buzz loud: %+v", p)
	}

	// Same-state heartbeat (away -> away) does NOT reset backoff -> +47m stays quiet!
	tSame := t0.Add(47 * time.Minute)
	h.setNow(tSame)
	h.OnPresenceUpdate("alice", h.tokens["alice"], "away", "away", "app", tSame)
	h.Add("started", model.Event{ID: store.NewID(), CameraID: "door", Label: "person", Score: 0.9, StartedAt: tSame, Zones: []string{}})
	if p := h.nextPush(t); p.aps["interruption-level"] != "passive" {
		t.Fatalf("same-state heartbeat should NOT reset backoff: %+v", p)
	}

	// 4. Loud APNs send failure resets backoff so failed delivery never eats the buzz slot!
	tFail := t0.Add(60 * time.Minute) // > 10m gap -> fresh loud buzz
	h.setNow(tFail)
	h.failNext.Store(true)
	h.Add("started", model.Event{ID: "e-fail", CameraID: "door", Label: "person", Score: 0.9, StartedAt: tFail, Zones: []string{}})
	// Wait until the failed send has completed (failNext flipped back to false).
	deadline = time.Now().Add(2 * time.Second)
	for h.failNext.Load() {
		if time.Now().After(deadline) {
			t.Fatal("failed APNs attempt did not fire")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Give the goroutine a brief moment to invoke OnLoudSendFailed, then send the next event 1 min later.
	time.Sleep(50 * time.Millisecond)
	tAfterFail := tFail.Add(time.Minute)
	h.setNow(tAfterFail)
	h.Add("started", model.Event{ID: "e-after-fail", CameraID: "door", Label: "person", Score: 0.9, StartedAt: tAfterFail, Zones: []string{}})
	if p := h.nextPush(t); p.aps["interruption-level"] != "time-sensitive" {
		t.Fatalf("event after failed loud APNs must buzz loud (not eat buzz slot): %+v", p)
	}
}
