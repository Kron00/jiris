package store

import (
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
