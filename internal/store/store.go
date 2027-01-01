// Package store keeps the settings, users, events and the index of recordings in SQLite.
//
// An update can go back to the version before it, so a change of the tables may only add
// things that an older version does not notice.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound = errors.New("not found")
	// ErrConflict says that something changed after the change that somebody wants to undo.
	ErrConflict = errors.New("changed since then")
)

// Kinds of objects.
const (
	Cameras       = "camera"
	Users         = "user"
	Profiles      = "profile"
	AlertRules    = "alert_rule"
	Settings      = "settings"
	Notifications = "notifications"
)

var migrations = []string{`
create table objects (kind text not null, id text not null, position integer not null, data text not null,
  primary key (kind, id)) without rowid;
create table changes (id integer primary key autoincrement, at integer not null, actor text not null, agent integer not null,
  operation text not null, kind text not null, target text not null, before text, after text);
create table tokens (id text primary key, user_id text not null, name text not null, role text not null, agent integer not null,
  hash blob not null unique, created_at integer not null, used_at integer);
create table push (token_id text primary key, kind text not null, address text not null, environment text not null);
create table motion (camera_id text not null, start_ms integer not null, end_ms integer not null, primary key (camera_id, start_ms)) without rowid;
create table exports (id text primary key, created_ms integer not null, data text not null);
create table state (name text primary key, value text not null);
create table secrets (name text primary key, value blob not null);
create table codes (hash blob primary key, user_id text not null, expires_at integer not null);
create table segments (camera_id text not null, start_ms integer not null, end_ms integer not null, path text not null unique,
  init_size integer not null, size integer not null, parts blob not null, primary key (camera_id, start_ms)) without rowid;
create index segments_by_age on segments (start_ms);
create table events (id text primary key, camera_id text not null, label text not null, start_ms integer not null, end_ms integer,
  starred integer not null default 0, reviewed integer not null default 0, data text not null);
create index events_by_age on events (start_ms);
create index events_by_camera on events (camera_id, start_ms);
`, `
alter table segments add column archived integer not null default 0; -- 1: the file is on the NAS
create index segments_by_place on segments (archived, start_ms);
`, `
alter table codes add column made_by text not null default ''; -- the token that asked for it
`, `
create index if not exists events_by_age_id on events (start_ms, id);
`, `
create table if not exists presence (
  user_id text primary key,
  token_id text not null,
  state text not null,
  phone_ms integer not null,
  seen_ms integer not null
);
create table if not exists mutes (
  user_id text not null,
  camera_id text not null,
  until_ms integer not null,
  primary key (user_id, camera_id)
) without rowid;
`}

// Store is the database. It is safe for several goroutines.
type Store struct{ db *sql.DB }

// Open opens the database, and makes it when there is none.
func Open(path string) (*Store, error) {
	// It holds the passwords of the cameras.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	file.Close()
	// full: a change is on the disk when its call returns. With normal, a power cut took the last minute
	// back, and with it a sign-out, or that a pairing code was used. There are only a few writes a minute.
	db, err := sql.Open("sqlite", "file:"+path+"?_txlock=immediate&_pragma=journal_mode(wal)&_pragma=synchronous(full)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	s := &Store{db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow("pragma user_version").Scan(&version); err != nil {
		return err
	}
	// A higher version is from a newer JIris that was rolled back. Its tables still fit.
	for ; version < len(migrations); version++ {
		err := s.write(context.Background(), func(tx *sql.Tx) error {
			if _, err := tx.Exec(migrations[version]); err != nil {
				return err
			}
			_, err := tx.Exec(fmt.Sprintf("pragma user_version = %d", version+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("database version %d: %w", version+1, err)
		}
	}
	return nil
}

func (s *Store) write(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// NewID makes a short random name for an object.
func NewID() string { return strings.ToLower(rand.Text()[:16]) }

// Actor is who changes something.
type Actor struct {
	Name  string
	Agent bool
}

// Change is one line in the history of the settings.
type Change struct {
	ID        int64
	At        time.Time
	Actor     Actor
	Operation string
	Kind      string
	Target    string
	Before    json.RawMessage // nil when it was created
	After     json.RawMessage // nil when it was deleted
}

// Get reads an object into v.
func (s *Store) Get(ctx context.Context, kind, id string, v any) error {
	var data string
	err := s.db.QueryRowContext(ctx, "select data from objects where kind = ? and id = ?", kind, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(data), v)
}

// List reads all objects of a kind, in the owner's order.
func List[T any](ctx context.Context, s *Store, kind string) ([]T, error) {
	rows, err := s.db.QueryContext(ctx, "select data from objects where kind = ? order by position, id", kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []T{}
	for rows.Next() {
		var data string
		var v T
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	return list, rows.Err()
}

// Edit changes one object and writes down who did it. f gets the object as it is now, or nil when
// there is none, and returns the new one, or nil to delete it. Nobody else can change it in between.
func (s *Store) Edit(ctx context.Context, by Actor, operation, kind, id string, f func(now json.RawMessage) (any, error)) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		now, err := current(ctx, tx, kind, id)
		if err != nil {
			return err
		}
		v, err := f(now)
		if err != nil {
			return err
		}
		var after json.RawMessage
		if v != nil {
			if after, err = json.Marshal(v); err != nil {
				return err
			}
		}
		return put(ctx, tx, by, operation, kind, id, now, after)
	})
}

func current(ctx context.Context, tx *sql.Tx, kind, id string) (json.RawMessage, error) {
	var data string
	err := tx.QueryRowContext(ctx, "select data from objects where kind = ? and id = ?", kind, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return json.RawMessage(data), err
}

func put(ctx context.Context, tx *sql.Tx, by Actor, operation, kind, id string, before, after json.RawMessage) error {
	if string(before) == string(after) {
		return nil
	}
	var err error
	if after == nil {
		_, err = tx.ExecContext(ctx, "delete from objects where kind = ? and id = ?", kind, id)
	} else {
		_, err = tx.ExecContext(ctx, `insert into objects (kind, id, position, data)
			values (?1, ?2, (select coalesce(max(position), 0) + 1 from objects where kind = ?1), ?3)
			on conflict (kind, id) do update set data = excluded.data`, kind, id, string(after))
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `insert into changes (at, actor, agent, operation, kind, target, before, after) values (?, ?, ?, ?, ?, ?, ?, ?)`,
		time.Now().UnixMilli(), by.Name, by.Agent, operation, kind, id, text(before), text(after))
	return err
}

func text(data json.RawMessage) any {
	if data == nil {
		return nil
	}
	return string(data)
}

// Order puts the objects of a kind into this order. Objects that are not in the list come last.
func (s *Store) Order(ctx context.Context, kind string, ids []string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "update objects set position = position + ? where kind = ?", len(ids)+1, kind); err != nil {
			return err
		}
		for i, id := range ids {
			if _, err := tx.ExecContext(ctx, "update objects set position = ? where kind = ? and id = ?", i+1, kind, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// Changes reads the history, newest first. before is the ID of the last one that the caller has, or 0.
func (s *Store) Changes(ctx context.Context, before int64, limit int) ([]Change, error) {
	rows, err := s.db.QueryContext(ctx, `select id, at, actor, agent, operation, kind, target, before, after from changes
		where ?1 = 0 or id < ?1 order by id desc limit ?2`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Change{}
	for rows.Next() {
		c, err := scanChange(rows.Scan)
		if err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

func scanChange(scan func(...any) error) (Change, error) {
	var c Change
	var at int64
	var before, after sql.NullString
	err := scan(&c.ID, &at, &c.Actor.Name, &c.Actor.Agent, &c.Operation, &c.Kind, &c.Target, &before, &after)
	c.At = time.UnixMilli(at).UTC()
	if before.Valid {
		c.Before = json.RawMessage(before.String)
	}
	if after.Valid {
		c.After = json.RawMessage(after.String)
	}
	return c, err
}

// Undo puts back what a change replaced. It fails with ErrConflict when the object changed again.
func (s *Store) Undo(ctx context.Context, by Actor, id int64) (Change, error) {
	var c Change
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		c, err = scanChange(tx.QueryRowContext(ctx, `select id, at, actor, agent, operation, kind, target, before, after
			from changes where id = ?`, id).Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		now, err := current(ctx, tx, c.Kind, c.Target)
		if err != nil {
			return err
		}
		if string(now) != string(c.After) {
			return ErrConflict
		}
		return put(ctx, tx, by, "undoChange", c.Kind, c.Target, now, c.Before)
	})
	return c, err
}

// KindOfChange says which kind of object a change was about.
func (s *Store) KindOfChange(ctx context.Context, id int64) (string, error) {
	kind, _, err := s.ChangeInfo(ctx, id)
	return kind, err
}

// ChangeInfo says which kind and target object a change was about.
func (s *Store) ChangeInfo(ctx context.Context, id int64) (kind, target string, err error) {
	err = s.db.QueryRowContext(ctx, "select kind, target from changes where id = ?", id).Scan(&kind, &target)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	return kind, target, err
}
