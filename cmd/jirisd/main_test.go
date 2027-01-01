package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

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
