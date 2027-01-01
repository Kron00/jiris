package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	// ErrOtherPhone says another phone already owns presence for this user.
	ErrOtherPhone = errors.New("another phone reports presence for this user")
	// ErrStale says a presence update is strictly older than the last accepted one from this phone.
	ErrStale = errors.New("older than last presence update")
)

// Presence is one user's latest phone presence report.
type Presence struct {
	UserID  string
	TokenID string
	State   string
	PhoneAt time.Time
	SeenAt  time.Time
}

// Mute is one user's temporary mute of one camera.
type Mute struct {
	UserID   string
	CameraID string
	Until    time.Time
}

// PutPresence updates or creates a user's presence row without writing to the changes history.
// Only source "app" may switch ownership from a different token_id; fence and lan get ErrOtherPhone.
// Reports from the same phone with phoneAt strictly older than the stored phone_ms get ErrStale.
// Future phoneAt timestamps are clamped to now.
func (s *Store) PutPresence(ctx context.Context, userID, tokenID, state, source string, phoneAt, now time.Time) (saved Presence, prevState string, switched bool, err error) {
	nowMS := now.UnixMilli()
	phoneMS := min(phoneAt.UnixMilli(), nowMS)
	err = s.write(ctx, func(tx *sql.Tx) error {
		var existingToken, existingState string
		var existingPhoneMS int64
		qErr := tx.QueryRowContext(ctx, "select token_id, state, phone_ms from presence where user_id = ?", userID).Scan(&existingToken, &existingState, &existingPhoneMS)
		switch {
		case errors.Is(qErr, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx, "insert into presence (user_id, token_id, state, phone_ms, seen_ms) values (?, ?, ?, ?, ?)",
				userID, tokenID, state, phoneMS, nowMS); err != nil {
				return err
			}
		case qErr != nil:
			return qErr
		case existingToken != tokenID:
			if source != "app" {
				return ErrOtherPhone
			}
			prevState = existingState
			switched = true
			if _, err := tx.ExecContext(ctx, "update presence set token_id = ?, state = ?, phone_ms = ?, seen_ms = ? where user_id = ?",
				tokenID, state, phoneMS, nowMS, userID); err != nil {
				return err
			}
		default:
			if phoneMS < existingPhoneMS {
				return ErrStale
			}
			prevState = existingState
			if _, err := tx.ExecContext(ctx, "update presence set state = ?, phone_ms = ?, seen_ms = ? where user_id = ?",
				state, phoneMS, nowMS, userID); err != nil {
				return err
			}
		}
		saved = Presence{
			UserID:  userID,
			TokenID: tokenID,
			State:   state,
			PhoneAt: time.UnixMilli(phoneMS).UTC(),
			SeenAt:  time.UnixMilli(nowMS).UTC(),
		}
		return nil
	})
	return saved, prevState, switched, err
}

// DeletePresence removes this phone's presence row if it owns it.
func (s *Store) DeletePresence(ctx context.Context, userID, tokenID string) (bool, error) {
	result, err := s.db.ExecContext(ctx, "delete from presence where user_id = ? and token_id = ?", userID, tokenID)
	if err != nil {
		return false, err
	}
	n, _ := result.RowsAffected()
	return n > 0, nil
}

// Presence returns the active presence row for one user, or ErrNotFound.
func (s *Store) Presence(ctx context.Context, userID string) (Presence, error) {
	var p Presence
	var phoneMS, seenMS int64
	err := s.db.QueryRowContext(ctx, `select p.user_id, p.token_id, p.state, p.phone_ms, p.seen_ms
		from presence p join tokens t on t.id = p.token_id where p.user_id = ?`, userID).
		Scan(&p.UserID, &p.TokenID, &p.State, &phoneMS, &seenMS)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.PhoneAt = time.UnixMilli(phoneMS).UTC()
	p.SeenAt = time.UnixMilli(seenMS).UTC()
	return p, nil
}

// AllPresence returns all presence rows whose token still exists.
func (s *Store) AllPresence(ctx context.Context) ([]Presence, error) {
	rows, err := s.db.QueryContext(ctx, `select p.user_id, p.token_id, p.state, p.phone_ms, p.seen_ms
		from presence p join tokens t on t.id = p.token_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Presence{}
	for rows.Next() {
		var p Presence
		var phoneMS, seenMS int64
		if err := rows.Scan(&p.UserID, &p.TokenID, &p.State, &phoneMS, &seenMS); err != nil {
			return nil, err
		}
		p.PhoneAt = time.UnixMilli(phoneMS).UTC()
		p.SeenAt = time.UnixMilli(seenMS).UTC()
		list = append(list, p)
	}
	return list, rows.Err()
}

// SetMute saves a temporary camera mute for one user without writing to the changes history.
func (s *Store) SetMute(ctx context.Context, userID, cameraID string, until time.Time) error {
	_, err := s.db.ExecContext(ctx, `insert into mutes (user_id, camera_id, until_ms) values (?, ?, ?)
		on conflict (user_id, camera_id) do update set until_ms = excluded.until_ms`, userID, cameraID, until.UnixMilli())
	return err
}

// DeleteMute removes a camera mute for one user.
func (s *Store) DeleteMute(ctx context.Context, userID, cameraID string) error {
	_, err := s.db.ExecContext(ctx, "delete from mutes where user_id = ? and camera_id = ?", userID, cameraID)
	return err
}

// Mutes prunes expired mutes for userID and returns the active ones (until_ms > now).
func (s *Store) Mutes(ctx context.Context, userID string, now time.Time) ([]Mute, error) {
	nowMS := now.UnixMilli()
	if _, err := s.db.ExecContext(ctx, "delete from mutes where user_id = ? and until_ms <= ?", userID, nowMS); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "select user_id, camera_id, until_ms from mutes where user_id = ? and until_ms > ? order by camera_id", userID, nowMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Mute{}
	for rows.Next() {
		var m Mute
		var untilMS int64
		if err := rows.Scan(&m.UserID, &m.CameraID, &untilMS); err != nil {
			return nil, err
		}
		m.Until = time.UnixMilli(untilMS).UTC()
		list = append(list, m)
	}
	return list, rows.Err()
}

// CameraMutes returns active mutes (until_ms > now) for one camera keyed by user_id.
func (s *Store) CameraMutes(ctx context.Context, cameraID string, now time.Time) (map[string]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, "select user_id, until_ms from mutes where camera_id = ? and until_ms > ?", cameraID, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mutes := map[string]time.Time{}
	for rows.Next() {
		var userID string
		var untilMS int64
		if err := rows.Scan(&userID, &untilMS); err != nil {
			return nil, err
		}
		mutes[userID] = time.UnixMilli(untilMS).UTC()
	}
	return mutes, rows.Err()
}

// PruneMutes deletes all expired mutes across all users.
func (s *Store) PruneMutes(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, "delete from mutes where until_ms <= ?", now.UnixMilli())
	return err
}

// ForgetUser deletes notification preferences, presence, and mutes belonging to a deleted user.
func (s *Store) ForgetUser(ctx context.Context, userID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "delete from objects where kind = ? and id = ?", Notifications, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "delete from presence where user_id = ?", userID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "delete from mutes where user_id = ?", userID)
		return err
	})
}

// ForgetCameraMutes deletes all mutes targeting a deleted camera.
func (s *Store) ForgetCameraMutes(ctx context.Context, cameraID string) error {
	_, err := s.db.ExecContext(ctx, "delete from mutes where camera_id = ?", cameraID)
	return err
}
