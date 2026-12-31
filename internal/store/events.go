package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Kron00/jiris/internal/model"
)

// SaveEvent adds an event or replaces it. What a person set (starred, reviewed, note) stays.
func (s *Store) SaveEvent(ctx context.Context, e model.Event) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	var end any
	if e.EndedAt != nil {
		end = e.EndedAt.UnixMilli()
	}
	_, err = s.db.ExecContext(ctx, `insert into events (id, camera_id, label, start_ms, end_ms, data) values (?, ?, ?, ?, ?, ?)
		on conflict (id) do update set label = excluded.label, end_ms = excluded.end_ms, data = json_set(excluded.data, '$.note', json_extract(events.data, '$.note'))`,
		e.ID, e.CameraID, e.Label, e.StartedAt.UnixMilli(), end, string(data))
	return err
}

// EventFilter chooses events. Empty fields do not count.
type EventFilter struct {
	CameraIDs, Labels []string // nil: all
	From, To          time.Time
	Zone              string
	Starred, Reviewed *bool
	BeforeMS          int64 // the start and
	BeforeID          string
	Limit             int
}

func many(n int) string { return "(?" + strings.Repeat(", ?", n-1) + ")" }

// Events reads events, newest first.
func (s *Store) Events(ctx context.Context, f EventFilter) ([]model.Event, error) {
	query, args := "select data, starred, reviewed from events where 1", []any{}
	add := func(text string, values ...any) { query += " and " + text; args = append(args, values...) }
	list := func(column string, values []string) {
		if values == nil {
			return
		}
		if len(values) == 0 {
			add("0")
			return
		}
		all := make([]any, len(values))
		for i, v := range values {
			all[i] = v
		}
		add(column+" in "+many(len(values)), all...)
	}
	list("camera_id", f.CameraIDs)
	list("label", f.Labels)
	if !f.From.IsZero() {
		add("coalesce(end_ms, start_ms) >= ?", f.From.UnixMilli())
	}
	if !f.To.IsZero() {
		add("start_ms < ?", f.To.UnixMilli())
	}
	if f.Zone != "" {
		add("exists (select 1 from json_each(events.data, '$.zones') z where z.value = ?)", f.Zone)
	}
	if f.Starred != nil {
		add("starred = ?", *f.Starred)
	}
	if f.Reviewed != nil {
		add("reviewed = ?", *f.Reviewed)
	}
	if f.BeforeID != "" {
		add("(start_ms, id) < (?, ?)", f.BeforeMS, f.BeforeID)
	}
	rows, err := s.db.QueryContext(ctx, query+" order by start_ms desc, id desc limit ?", append(args, f.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []model.Event{}
	for rows.Next() {
		e, err := scanEvent(rows.Scan)
		if err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

func scanEvent(scan func(...any) error) (model.Event, error) {
	var e model.Event
	var data string
	var starred, reviewed bool
	if err := scan(&data, &starred, &reviewed); err != nil {
		return e, err
	}
	err := json.Unmarshal([]byte(data), &e)
	e.Starred, e.Reviewed = starred, reviewed
	return e, err
}

func (s *Store) Event(ctx context.Context, id string) (model.Event, error) {
	e, err := scanEvent(s.db.QueryRowContext(ctx, "select data, starred, reviewed from events where id = ?", id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return e, err
}

// MarkEvent changes what a person can set. nil stays as it is.
func (s *Store) MarkEvent(ctx context.Context, id string, starred, reviewed *bool, note *string) error {
	result, err := s.db.ExecContext(ctx, `update events set starred = coalesce(?1, starred), reviewed = coalesce(?2, reviewed),
		data = iif(?3 is null, data, json_set(data, '$.note', ?3)) where id = ?4`, starred, reviewed, note, id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteEvent(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, "delete from events where id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// EndEvents ends events that a power cut left open.
func (s *Store) EndEvents(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `update events set end_ms = start_ms, data = json_set(data, '$.ended_at', json_extract(data, '$.started_at')) where end_ms is null`)
	return err
}

// OldEvents finds events that have no recording any more, so that they can go too.
func (s *Store) OldEvents(ctx context.Context, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `select id from events e where starred = 0 and end_ms < ?1 and
		start_ms < coalesce((select min(start_ms) from segments s where s.camera_id = e.camera_id), ?2) limit ?3`,
		time.Now().Add(-24*time.Hour).UnixMilli(), time.Now().AddDate(0, 0, -30).UnixMilli(), limit) // 30 days for a camera that records nothing
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		list = append(list, id)
	}
	return list, rows.Err()
}

func (s *Store) AddMotion(ctx context.Context, cameraID string, r Range) error {
	_, err := s.db.ExecContext(ctx, "insert or replace into motion (camera_id, start_ms, end_ms) values (?, ?, ?)", cameraID, r.From.UnixMilli(), r.To.UnixMilli())
	return err
}

func (s *Store) Motion(ctx context.Context, cameraID string, from, to time.Time) ([]Range, error) {
	rows, err := s.db.QueryContext(ctx, "select start_ms, end_ms from motion where camera_id = ? and start_ms < ? and end_ms > ? order by start_ms",
		cameraID, to.UnixMilli(), from.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Range{}
	for rows.Next() {
		var start, end int64
		if err := rows.Scan(&start, &end); err != nil {
			return nil, err
		}
		list = append(list, Range{time.UnixMilli(start).UTC(), time.UnixMilli(end).UTC()})
	}
	return list, rows.Err()
}

// Unneeded finds files of a camera that records only events: old enough, and with no event near them.
func (s *Store) Unneeded(ctx context.Context, cameraID string, before time.Time, pre, post time.Duration, limit int) ([]OldSegment, error) {
	rows, err := s.db.QueryContext(ctx, `select camera_id, path, start_ms, size, archived from segments s where camera_id = ?1 and end_ms < ?2
		and not exists (select 1 from events e where e.camera_id = ?1 and e.start_ms - ?3 < s.end_ms and coalesce(e.end_ms, ?2) + ?4 > s.start_ms)
		order by start_ms limit ?5`, cameraID, before.UnixMilli(), pre.Milliseconds(), post.Milliseconds(), limit)
	if err != nil {
		return nil, err
	}
	return scanOld(rows)
}

// CameraBytes says how much a camera has recorded.
func (s *Store) CameraBytes(ctx context.Context, cameraID string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "select coalesce(sum(size), 0) from segments where camera_id = ?", cameraID).Scan(&n)
	return n, err
}

// ForgetMotion deletes motion that is older than every recording, and very old history.
func (s *Store) ForgetMotion(ctx context.Context, before time.Time) error {
	_, err := s.db.ExecContext(ctx, "delete from motion where end_ms < ?", before.UnixMilli())
	return err
}

// State is something that the box remembers and that is not a setting. No value is no error.
func (s *Store) State(ctx context.Context, name string, v any) error {
	var text string
	err := s.db.QueryRowContext(ctx, "select value from state where name = ?", name).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(text), v)
}

func (s *Store) SetState(ctx context.Context, name string, v any) error {
	text, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "insert or replace into state (name, value) values (?, ?)", name, string(text))
	return err
}
