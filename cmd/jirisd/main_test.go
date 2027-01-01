package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

func TestDisplaySocketPathAndListenUnix(t *testing.T) {
	// Unset env uses default path and marks explicit=false.
	t.Setenv("JIRIS_DISPLAY_SOCKET", "")
	os.Unsetenv("JIRIS_DISPLAY_SOCKET")
	if path, explicit := displaySocketPath(); path != defaultDisplaySocket || explicit {
		t.Fatalf("unset env: got (%q, %v), want (%q, false)", path, explicit, defaultDisplaySocket)
	}

	// Explicit empty env disables the display socket.
	t.Setenv("JIRIS_DISPLAY_SOCKET", "")
	if path, explicit := displaySocketPath(); path != "" || !explicit {
		t.Fatalf("empty env: got (%q, %v), want (\"\", true)", path, explicit)
	}

	// Explicit custom path is honored.
	dir, err := os.MkdirTemp("", "jiris-sock-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	custom := filepath.Join(dir, "display.sock")
	t.Setenv("JIRIS_DISPLAY_SOCKET", custom)
	if path, explicit := displaySocketPath(); path != custom || !explicit {
		t.Fatalf("custom env: got (%q, %v), want (%q, true)", path, explicit, custom)
	}

	// listenUnix creates socket with exact mode and replaces stale socket files.
	if err := os.WriteFile(custom, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := listenUnix(custom, 0o660)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	info, err := os.Stat(custom)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o660 {
		t.Fatalf("socket mode = %o, want 0660", mode)
	}

	// Missing parent directory returns os.ErrNotExist so optional default skips cleanly.
	_, err = listenUnix(filepath.Join(dir, "missing", "display.sock"), 0o660)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing parent dir err = %v, want os.ErrNotExist", err)
	}
}

func TestEventToSendPreservesUserFlags(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "jiris.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := t.Context()
	started := time.Now().UTC().Truncate(time.Second)
	initial := model.Event{
		ID:           "ev-live-1",
		CameraID:     "cam0",
		Label:        "person",
		StartedAt:    started,
		Score:        0.72,
		Zones:        []string{"drive"},
		HasRecording: true,
	}
	if err := db.SaveEvent(ctx, initial); err != nil {
		t.Fatal(err)
	}

	// User marks the ongoing event as starred, reviewed, and adds a note.
	starred, reviewed, note := true, true, "delivery"
	if err := db.MarkEvent(ctx, initial.ID, &starred, &reviewed, &note); err != nil {
		t.Fatal(err)
	}

	// Watcher saves a later update from its in-memory track, which has no user flags.
	updated := model.Event{
		ID:           initial.ID,
		CameraID:     initial.CameraID,
		Label:        "person",
		StartedAt:    started,
		Score:        0.93,
		Zones:        []string{"drive", "porch"},
		HasRecording: true,
	}
	if err := db.SaveEvent(ctx, updated); err != nil {
		t.Fatal(err)
	}

	sent := eventToSend(ctx, db, updated)
	if !sent.Starred || !sent.Reviewed || sent.Note != "delivery" {
		t.Fatalf("user flags lost: starred=%v reviewed=%v note=%q", sent.Starred, sent.Reviewed, sent.Note)
	}
	if sent.Score != 0.93 || len(sent.Zones) != 2 {
		t.Fatalf("watcher fields not updated: score=%v zones=%v", sent.Score, sent.Zones)
	}

	// Still preserves flags when parent context is cancelled (e.g. shutdown event.ended).
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	endedAt := started.Add(10 * time.Second)
	updated.EndedAt = &endedAt
	if err := db.SaveEvent(ctx, updated); err != nil {
		t.Fatal(err)
	}
	sentEnded := eventToSend(cancelled, db, updated)
	if !sentEnded.Starred || !sentEnded.Reviewed || sentEnded.Note != "delivery" || sentEnded.EndedAt == nil {
		t.Fatalf("shutdown eventToSend lost fields: %+v", sentEnded)
	}
}
