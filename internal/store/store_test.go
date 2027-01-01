package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/record"
)

type thing struct{ Name, Password string }

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "jiris.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func set(t *testing.T, s *Store, by, id string, v any) {
	t.Helper()
	err := s.Edit(t.Context(), Actor{by, by == "agent"}, "set", Cameras, id, func(json.RawMessage) (any, error) { return v, nil })
	if err != nil {
		t.Fatal(err)
	}
}

func TestHistoryAndUndo(t *testing.T) {
	s, ctx := open(t), t.Context()
	set(t, s, "sam", "a", thing{Name: "Door"})
	set(t, s, "agent", "a", thing{Name: "Garage"})
	set(t, s, "agent", "a", thing{Name: "Garage"}) // nothing changed, so no line in the history
	history, err := s.Changes(ctx, 0, 10)
	if err != nil || len(history) != 2 || !history[0].Actor.Agent || history[1].Before != nil {
		t.Fatalf("%v %+v", err, history)
	}
	// The first change is not the last word any more.
	if _, err := s.Undo(ctx, Actor{Name: "sam"}, history[1].ID); !errors.Is(err, ErrConflict) {
		t.Errorf("undo of an old change: %v", err)
	}
	if _, err := s.Undo(ctx, Actor{Name: "sam"}, history[0].ID); err != nil {
		t.Fatal(err)
	}
	var now thing
	if err := s.Get(ctx, Cameras, "a", &now); err != nil || now.Name != "Door" {
		t.Errorf("%v %+v", err, now)
	}
	set(t, s, "agent", "a", nil)
	if err := s.Get(ctx, Cameras, "a", &now); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted: %v", err)
	}
	history, _ = s.Changes(ctx, 0, 1)
	if _, err := s.Undo(ctx, Actor{Name: "sam"}, history[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Get(ctx, Cameras, "a", &now); err != nil || now.Name != "Door" {
		t.Errorf("undo of a delete: %v %+v", err, now)
	}
}

func TestAnErrorChangesNothing(t *testing.T) {
	s, wrong := open(t), errors.New("wrong")
	set(t, s, "sam", "a", thing{Name: "Door"})
	err := s.Edit(t.Context(), Actor{}, "set", Cameras, "a", func(json.RawMessage) (any, error) { return thing{}, wrong })
	var now thing
	if s.Get(t.Context(), Cameras, "a", &now); !errors.Is(err, wrong) || now.Name != "Door" {
		t.Errorf("%v %+v", err, now)
	}
}

func TestOrder(t *testing.T) {
	s, ctx := open(t), t.Context()
	for _, id := range []string{"a", "b", "c", "d"} {
		set(t, s, "sam", id, thing{Name: id})
	}
	if err := s.Order(ctx, Cameras, []string{"c", "a"}); err != nil {
		t.Fatal(err)
	}
	set(t, s, "sam", "e", thing{Name: "e"})
	list, err := List[thing](ctx, s, Cameras)
	var names string
	for _, v := range list {
		names += v.Name
	}
	if err != nil || names != "cabde" {
		t.Errorf("%v %s", err, names)
	}
}

func TestAnOlderVersionOpensTheDatabaseOfANewerOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jiris.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	set(t, s, "sam", "a", thing{Name: "Door"})
	if _, err := s.db.Exec("create table later (x); pragma user_version = 99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var now thing
	if err := s.Get(t.Context(), Cameras, "a", &now); err != nil {
		t.Error(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("other users can read the passwords: %v", info.Mode())
	}
}

func TestRecordings(t *testing.T) {
	s, ctx := open(t), t.Context()
	day := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(minute int) time.Time { return day.Add(time.Duration(minute) * time.Minute) }
	for _, minute := range []int{0, 1, 2, 10} {
		seg := record.Segment{Path: at(minute).Format("15-04") + ".mp4", Start: at(minute), End: at(minute + 1), InitSize: 700, Size: 5000,
			Parts: []record.Part{{Offset: 700, Size: 4300, Duration: time.Minute, Key: true}}}
		if err := s.AddSegment(ctx, "cam", seg); err != nil {
			t.Fatal(err)
		}
		got, err := s.Segments(ctx, "cam", at(minute), at(minute+1))
		if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], seg) {
			t.Errorf("%v %+v", err, got)
		}
	}
	ranges, err := s.Recorded(ctx, "cam", day, at(60))
	if want := []Range{{at(0), at(3)}, {at(10), at(11)}}; err != nil || !reflect.DeepEqual(ranges, want) {
		t.Errorf("%v %+v", err, ranges)
	}
	// Somebody starred what happened in minute 0, so the files around it stay.
	if _, err := s.db.Exec("insert into events (id, camera_id, label, start_ms, end_ms, starred, data) values ('e', 'cam', 'person', ?, ?, 1, '{}')",
		at(0).UnixMilli(), at(0).Add(20*time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	old, err := s.Oldest(ctx, "", time.Time{}, 10)
	if err != nil || len(old) != 2 || old[0].Path != "00-02.mp4" {
		t.Fatalf("%v %+v", err, old)
	}
	if err := s.ForgetSegments(ctx, old[:1]); err != nil {
		t.Fatal(err)
	}
	if has, _, err := s.HasSegment(ctx, "00-02.mp4"); has || err != nil {
		t.Error(has, err)
	}
}

// A sign-out or a used pairing code must not come back after a power cut.
func TestChangesAreOnTheDisk(t *testing.T) {
	s := open(t)
	var level int
	if err := s.db.QueryRow("pragma synchronous").Scan(&level); err != nil || level != 2 {
		t.Fatalf("synchronous is %d and not 2, which is full: %v", level, err)
	}
	const changes = 50
	start := time.Now()
	for i := range changes {
		if err := s.SetState(t.Context(), "test", i); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%v for one change", time.Since(start)/changes)
}

func openRawSQLite(path string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+path+"?_txlock=immediate&_pragma=journal_mode(wal)&_pragma=synchronous(full)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
}

func TestMigration5AndV015RollbackCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v015.db")
	// 1. Build a real v0.1.5 schema DB (migrations 1..4, user_version = 4) with existing data.
	raw, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	raw.Close()

	v015Migrations := migrations[:4]
	if len(migrations) != 5 {
		t.Fatalf("expected 5 migrations, got %d", len(migrations))
	}
	db, err := openRawSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, sqlText := range v015Migrations {
		if _, err := db.Exec(sqlText); err != nil {
			db.Close()
			t.Fatalf("v0.1.5 migration %d: %v", i+1, err)
		}
		if _, err := db.Exec("pragma user_version = " + string(rune('1'+i))); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`insert into objects (kind, id, position, data) values ('camera', 'cam1', 1, '{"id":"cam1","name":"Door"}')`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into tokens (id, user_id, name, role, agent, hash, created_at) values ('tok1', 'u1', 'phone', 'admin', 0, X'0102', 1000)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	// 2. Open with current Store (migrates 4 -> 5), verify version 5, existing data, and new tables.
	s, err := Open(path)
	if err != nil {
		t.Fatalf("migrate v0.1.5 -> v5: %v", err)
	}
	var version int
	if err := s.db.QueryRow("pragma user_version").Scan(&version); err != nil || version != 5 {
		s.Close()
		t.Fatalf("version=%d err=%v, want 5", version, err)
	}
	var cam thing
	if err := s.Get(t.Context(), Cameras, "cam1", &cam); err != nil || cam.Name != "Door" {
		s.Close()
		t.Fatalf("existing camera lost after migration: %v %+v", err, cam)
	}

	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	if _, _, _, err := s.PutPresence(t.Context(), "u1", "tok1", "home", "app", t0, t0); err != nil {
		s.Close()
		t.Fatalf("PutPresence on migrated DB: %v", err)
	}
	if err := s.SetMute(t.Context(), "u1", "cam1", t0.Add(30*time.Minute)); err != nil {
		s.Close()
		t.Fatalf("SetMute on migrated DB: %v", err)
	}
	// Verify presence and mutes never wrote into changes.
	changes, err := s.Changes(t.Context(), 0, 10)
	if err != nil || len(changes) != 0 {
		s.Close()
		t.Fatalf("presence/mutes polluted changes: %v %+v", err, changes)
	}
	// Store notifications preference object.
	if err := s.Edit(t.Context(), Actor{Name: "owner"}, "updateNotifications", Notifications, "u1", func(json.RawMessage) (any, error) {
		return map[string]any{"quiet_when_home": true}, nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	// 3. Simulate rollback to v0.1.5: open the v5 DB using ONLY the v0.1.5 migration list (len 4).
	oldDB, err := openRawSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer oldDB.Close()
	oldStore := &Store{db: oldDB}
	var rolledVersion int
	if err := oldStore.db.QueryRow("pragma user_version").Scan(&rolledVersion); err != nil || rolledVersion != 5 {
		t.Fatalf("rolledVersion=%d err=%v", rolledVersion, err)
	}
	// Re-run v0.1.5's exact migration loop against the v5 DB: must be a clean no-op.
	for v := rolledVersion; v < len(v015Migrations); v++ {
		t.Fatalf("v0.1.5 migration loop should not run on version %d", rolledVersion)
	}
	// v0.1.5 can still read/write all v0.1.5 tables without errors.
	if err := oldStore.Get(t.Context(), Cameras, "cam1", &cam); err != nil || cam.Name != "Door" {
		t.Fatalf("v0.1.5 Get camera on v5 DB failed: %v %+v", err, cam)
	}
	if _, err := oldStore.TokenByID(t.Context(), "tok1"); err != nil {
		t.Fatalf("v0.1.5 TokenByID on v5 DB failed: %v", err)
	}
	set(t, oldStore, "sam", "cam2", thing{Name: "Yard"})
	if err := oldStore.Get(t.Context(), Cameras, "cam2", &cam); err != nil || cam.Name != "Yard" {
		t.Fatalf("v0.1.5 write on v5 DB failed: %v %+v", err, cam)
	}
}

func TestPresenceMutesAndCleanup(t *testing.T) {
	s, ctx := open(t), t.Context()
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := s.AddToken(ctx, Token{ID: "t1", UserID: "u1", Name: "p1", Role: "admin", CreatedAt: t0}, []byte("h1")); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToken(ctx, Token{ID: "t2", UserID: "u1", Name: "p2", Role: "admin", CreatedAt: t0}, []byte("h2")); err != nil {
		t.Fatal(err)
	}

	// Phone 1 sets home via fence.
	saved, prev, switched, err := s.PutPresence(ctx, "u1", "t1", "home", "fence", t0, t0)
	if err != nil || saved.State != "home" || prev != "" || switched {
		t.Fatalf("got %+v prev=%q switched=%v err=%v", saved, prev, switched, err)
	}
	// Phone 2 cannot hijack via fence or lan.
	for _, src := range []string{"fence", "lan"} {
		if _, _, _, err := s.PutPresence(ctx, "u1", "t2", "home", src, t0.Add(time.Second), t0.Add(time.Second)); !errors.Is(err, ErrOtherPhone) {
			t.Fatalf("source %s from other phone: got %v, want ErrOtherPhone", src, err)
		}
	}
	// Phone 2 MAY take ownership via app.
	saved, prev, switched, err = s.PutPresence(ctx, "u1", "t2", "away", "app", t0.Add(2*time.Second), t0.Add(2*time.Second))
	if err != nil || saved.TokenID != "t2" || saved.State != "away" || prev != "home" || !switched {
		t.Fatalf("app switch: %+v prev=%q switched=%v err=%v", saved, prev, switched, err)
	}
	// Monotonic at: strictly older rejected, equal accepted, future clamped.
	if _, _, _, err := s.PutPresence(ctx, "u1", "t2", "home", "fence", t0.Add(time.Second), t0.Add(3*time.Second)); !errors.Is(err, ErrStale) {
		t.Fatalf("stale report: got %v, want ErrStale", err)
	}
	saved, _, _, err = s.PutPresence(ctx, "u1", "t2", "home", "lan", t0.Add(2*time.Second), t0.Add(4*time.Second))
	if err != nil || saved.State != "home" {
		t.Fatalf("equal phone_ms lan: %+v err=%v", saved, err)
	}
	saved, _, _, err = s.PutPresence(ctx, "u1", "t2", "home", "app", t0.Add(time.Hour), t0.Add(5*time.Second))
	if err != nil || !saved.PhoneAt.Equal(t0.Add(5*time.Second)) {
		t.Fatalf("future clamping failed: %+v err=%v", saved, err)
	}
	// Non-owner DeletePresence is a no-op.
	if deleted, err := s.DeletePresence(ctx, "u1", "t1"); err != nil || deleted {
		t.Fatalf("non-owner delete: deleted=%v err=%v", deleted, err)
	}
	// Deleting the owning token deletes its presence row.
	if err := s.DeleteToken(ctx, "t2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Presence(ctx, "u1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("presence survived DeleteToken: %v", err)
	}

	// Mutes pruning and camera/user cleanup.
	if err := s.SetMute(ctx, "u1", "c1", t0.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMute(ctx, "u1", "c2", t0.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	active, err := s.Mutes(ctx, "u1", t0.Add(15*time.Minute))
	if err != nil || len(active) != 1 || active[0].CameraID != "c2" {
		t.Fatalf("Mutes pruning: %+v err=%v", active, err)
	}
	if err := s.ForgetCameraMutes(ctx, "c2"); err != nil {
		t.Fatal(err)
	}
	if active, err := s.Mutes(ctx, "u1", t0.Add(15*time.Minute)); err != nil || len(active) != 0 {
		t.Fatalf("ForgetCameraMutes: %+v err=%v", active, err)
	}
	// ForgetUser cleans notifications object, presence, and mutes.
	if err := s.Edit(ctx, Actor{Name: "u1"}, "updateNotifications", Notifications, "u1", func(json.RawMessage) (any, error) {
		return map[string]any{"quiet_when_home": true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.PutPresence(ctx, "u1", "t1", "home", "app", t0, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMute(ctx, "u1", "c1", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetUser(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	var prefs map[string]any
	if err := s.Get(ctx, Notifications, "u1", &prefs); !errors.Is(err, ErrNotFound) {
		t.Fatalf("notifications object survived ForgetUser: %v", err)
	}
	if _, err := s.Presence(ctx, "u1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("presence survived ForgetUser: %v", err)
	}
	if mutes, err := s.Mutes(ctx, "u1", t0); err != nil || len(mutes) != 0 {
		t.Fatalf("mutes survived ForgetUser: %+v err=%v", mutes, err)
	}
}
