package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Kron00/jiris/internal/model"
)

func (s *Store) SaveExport(ctx context.Context, e model.Export) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "insert or replace into exports (id, created_ms, data) values (?, ?, ?)", e.ID, e.CreatedAt.UnixMilli(), string(data))
	return err
}

// Exports reads all, newest first.
func (s *Store) Exports(ctx context.Context) ([]model.Export, error) {
	rows, err := s.db.QueryContext(ctx, "select data from exports order by created_ms desc, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []model.Export{}
	for rows.Next() {
		var data string
		var e model.Export
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			return nil, err
		}
		list = append(list, e)
	}
	return list, rows.Err()
}

func (s *Store) Export(ctx context.Context, id string) (model.Export, error) {
	var e model.Export
	var data string
	err := s.db.QueryRowContext(ctx, "select data from exports where id = ?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	if err != nil {
		return e, err
	}
	return e, json.Unmarshal([]byte(data), &e)
}

func (s *Store) DeleteExport(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, "delete from exports where id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
