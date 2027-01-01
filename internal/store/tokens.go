package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Token lets a phone or an agent in. The secret itself is not in the database.
type Token struct {
	ID, UserID, Name, Role string
	Agent                  bool
	CreatedAt              time.Time
	UsedAt                 *time.Time
}

// Create adds an object that must not exist.
func (s *Store) Create(ctx context.Context, by Actor, operation, kind, id string, v any) error {
	return s.Edit(ctx, by, operation, kind, id, func(now json.RawMessage) (any, error) {
		if now != nil {
			return nil, ErrConflict
		}
		return v, nil
	})
}

func (s *Store) AddToken(ctx context.Context, t Token, hash []byte) error {
	_, err := s.db.ExecContext(ctx, "insert into tokens (id, user_id, name, role, agent, hash, created_at) values (?, ?, ?, ?, ?, ?, ?)",
		t.ID, t.UserID, t.Name, t.Role, t.Agent, hash, t.CreatedAt.UnixMilli())
	return err
}

const tokenColumns = "id, user_id, name, role, agent, created_at, used_at"

func scanToken(scan func(...any) error) (Token, error) {
	var t Token
	var created int64
	var used sql.NullInt64
	err := scan(&t.ID, &t.UserID, &t.Name, &t.Role, &t.Agent, &created, &used)
	t.CreatedAt = time.UnixMilli(created).UTC()
	if used.Valid {
		at := time.UnixMilli(used.Int64).UTC()
		t.UsedAt = &at
	}
	return t, err
}

// TokenByHash finds a token and notes when it was used, at most once a minute.
func (s *Store) TokenByHash(ctx context.Context, hash []byte, now time.Time) (Token, error) {
	t, err := scanToken(s.db.QueryRowContext(ctx, "select "+tokenColumns+" from tokens where hash = ?", hash).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err == nil && (t.UsedAt == nil || now.Sub(*t.UsedAt) > time.Minute) {
		_, err = s.db.ExecContext(ctx, "update tokens set used_at = ? where id = ?", now.UnixMilli(), t.ID)
	}
	return t, err
}

func (s *Store) TokenByID(ctx context.Context, id string) (Token, error) {
	t, err := scanToken(s.db.QueryRowContext(ctx, "select "+tokenColumns+" from tokens where id = ?", id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// Secret is a random key of this box. The first call makes it. It is never in an answer or in the history.
func (s *Store) Secret(ctx context.Context, name string) ([]byte, error) {
	return s.Keep(ctx, name, func() ([]byte, error) {
		value := make([]byte, 32)
		rand.Read(value)
		return value, nil
	})
}

// Keep returns a secret of this box. make is called when there is none yet.
func (s *Store) Keep(ctx context.Context, name string, make func() ([]byte, error)) ([]byte, error) {
	var value []byte
	err := s.db.QueryRowContext(ctx, "select value from secrets where name = ?", name).Scan(&value)
	if !errors.Is(err, sql.ErrNoRows) {
		return value, err
	}
	if value, err = make(); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, "insert or ignore into secrets (name, value) values (?, ?)", name, value); err != nil {
		return nil, err
	}
	err = s.db.QueryRowContext(ctx, "select value from secrets where name = ?", name).Scan(&value)
	return value, err
}

func (s *Store) Tokens(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, "select "+tokenColumns+" from tokens order by created_at desc")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Token{}
	for rows.Next() {
		t, err := scanToken(rows.Scan)
		if err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// DeleteToken ends one token, and the codes with which its phone could come back: those of the same
// user, and those that it made for others.
func (s *Store) DeleteToken(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "delete from codes where made_by = ? or user_id = (select user_id from tokens where id = ?)", id, id); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, "delete from tokens where id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return forgetPush(ctx, tx)
	})
}

// SignOut ends all tokens of a user except one, also those of agents, and all codes for or from them.
func (s *Store) SignOut(ctx context.Context, userID, keep string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "delete from codes where user_id = ? or made_by in (select id from tokens where user_id = ?)", userID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "delete from tokens where user_id = ? and id <> ?", userID, keep); err != nil {
			return err
		}
		return forgetPush(ctx, tx)
	})
}

// forgetPush: a phone that signed out gets no more notifications and stops reporting presence.
func forgetPush(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "delete from push where token_id not in (select id from tokens)"); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "delete from presence where token_id not in (select id from tokens)")
	return err
}

// SignOutOthers ends all phones of a user except one, and the codes that nobody used yet. Tokens of
// agents stay: they are in the list of tokens, and each one is ended there.
func (s *Store) SignOutOthers(ctx context.Context, userID, keep string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "delete from codes where user_id = ? or made_by in (select id from tokens where user_id = ?)", userID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "delete from tokens where user_id = ? and id <> ? and not agent", userID, keep); err != nil {
			return err
		}
		return forgetPush(ctx, tx)
	})
}

// AddCode keeps a code for a user. madeBy is the token that asked for it, "" for the box itself.
func (s *Store) AddCode(ctx context.Context, hash []byte, userID, madeBy string, until time.Time) error {
	_, err := s.db.ExecContext(ctx, "insert or replace into codes (hash, user_id, made_by, expires_at) values (?, ?, ?, ?)", hash, userID, madeBy, until.UnixMilli())
	return err
}

// TakeCode uses up a code and says for whom it was.
func (s *Store) TakeCode(ctx context.Context, hash []byte, now time.Time) (string, error) {
	var userID string
	err := s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "delete from codes where expires_at < ?", now.UnixMilli()); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "delete from codes where hash = ? returning user_id", hash).Scan(&userID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return userID, err
}

// Push is where the notifications of one phone go.
type Push struct{ TokenID, UserID, Kind, Address, Environment string }

func (s *Store) SetPush(ctx context.Context, p Push) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		// The phone was handed on, or signed in again: only the newest sign-in gets notifications.
		if _, err := tx.ExecContext(ctx, "delete from push where address = ?", p.Address); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "insert or replace into push (token_id, kind, address, environment) values (?, ?, ?, ?)", p.TokenID, p.Kind, p.Address, p.Environment)
		return err
	})
}

func (s *Store) DeletePush(ctx context.Context, tokenID string) error {
	_, err := s.db.ExecContext(ctx, "delete from push where token_id = ?", tokenID)
	return err
}

func (s *Store) PushTargets(ctx context.Context) ([]Push, error) {
	rows, err := s.db.QueryContext(ctx, "select p.token_id, t.user_id, p.kind, p.address, p.environment from push p join tokens t on t.id = p.token_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Push
	for rows.Next() {
		var p Push
		if err := rows.Scan(&p.TokenID, &p.UserID, &p.Kind, &p.Address, &p.Environment); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}
