package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"time"

	"github.com/Kron00/jiris/internal/record"
)

// partBytes is the size of one part in the index: offset, size, microseconds and flags. A day of
// one camera is 86,400 parts, so JSON would be too large.
const partBytes = 8 + 4 + 4 + 1

func packParts(parts []record.Part) []byte {
	data := make([]byte, 0, len(parts)*partBytes)
	for _, p := range parts {
		data = binary.LittleEndian.AppendUint64(data, uint64(p.Offset))
		data = binary.LittleEndian.AppendUint32(data, uint32(p.Size))
		data = binary.LittleEndian.AppendUint32(data, uint32(p.Duration.Microseconds()))
		if p.Key {
			data = append(data, 1)
		} else {
			data = append(data, 0)
		}
	}
	return data
}

func unpackParts(data []byte) ([]record.Part, error) {
	if len(data)%partBytes != 0 {
		return nil, errors.New("the index of a recording is broken")
	}
	parts := make([]record.Part, 0, len(data)/partBytes)
	for ; len(data) > 0; data = data[partBytes:] {
		parts = append(parts, record.Part{
			Offset:   int64(binary.LittleEndian.Uint64(data)),
			Size:     int64(binary.LittleEndian.Uint32(data[8:])),
			Duration: time.Duration(binary.LittleEndian.Uint32(data[12:])) * time.Microsecond,
			Key:      data[16] == 1,
		})
	}
	return parts, nil
}

// AddSegment adds a complete file to the index.
func (s *Store) AddSegment(ctx context.Context, cameraID string, seg record.Segment) error {
	_, err := s.db.ExecContext(ctx, `insert into segments (camera_id, start_ms, end_ms, path, init_size, size, parts)
		values (?, ?, ?, ?, ?, ?, ?) on conflict do nothing`,
		cameraID, seg.Start.UnixMilli(), seg.End.UnixMilli(), seg.Path, seg.InitSize, seg.Size, packParts(seg.Parts))
	return err
}

// Segments reads the files of a camera that have something between from and to, oldest first.
func (s *Store) Segments(ctx context.Context, cameraID string, from, to time.Time) ([]record.Segment, error) {
	rows, err := s.db.QueryContext(ctx, `select start_ms, end_ms, path, init_size, size, parts, archived from segments
		where camera_id = ? and start_ms < ? and end_ms > ? order by start_ms`, cameraID, to.UnixMilli(), from.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []record.Segment
	for rows.Next() {
		var seg record.Segment
		var start, end int64
		var parts []byte
		if err := rows.Scan(&start, &end, &seg.Path, &seg.InitSize, &seg.Size, &parts, &seg.Archived); err != nil {
			return nil, err
		}
		seg.Start, seg.End = time.UnixMilli(start).UTC(), time.UnixMilli(end).UTC()
		if seg.Parts, err = unpackParts(parts); err != nil {
			return nil, err
		}
		list = append(list, seg)
	}
	return list, rows.Err()
}

// Range is a time with recordings.
type Range struct{ From, To time.Time }

// Recorded says when a camera has recordings between from and to. Files that follow each other are
// one range. A gap under two seconds is not worth showing.
func (s *Store) Recorded(ctx context.Context, cameraID string, from, to time.Time) ([]Range, error) {
	rows, err := s.db.QueryContext(ctx, `select start_ms, end_ms from segments
		where camera_id = ? and start_ms < ? and end_ms > ? order by start_ms`, cameraID, to.UnixMilli(), from.UnixMilli())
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
		r := Range{time.UnixMilli(start).UTC(), time.UnixMilli(end).UTC()}
		if n := len(list); n > 0 && r.From.Sub(list[n-1].To) < 2*time.Second {
			if r.To.After(list[n-1].To) {
				list[n-1].To = r.To
			}
			continue
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// OldSegment is a file that can be deleted.
type OldSegment struct {
	CameraID, Path string
	Start          time.Time
	Size           int64
	Archived       bool
}

// Oldest reads the oldest files that no starred event needs. cameraID "" means all cameras, and
// a zero before means any age.
func (s *Store) Oldest(ctx context.Context, cameraID string, before time.Time, limit int) ([]OldSegment, error) {
	return s.oldest(ctx, cameraID, before, limit, -1)
}

// OldestIn is like Oldest, only for files on the NAS or only for files on the disk of this PC.
func (s *Store) OldestIn(ctx context.Context, archived bool, cameraID string, before time.Time, limit int) ([]OldSegment, error) {
	if archived {
		return s.oldest(ctx, cameraID, before, limit, 1)
	}
	return s.oldest(ctx, cameraID, before, limit, 0)
}

// Local reads the oldest files that are not on the NAS yet, also those of starred events.
func (s *Store) Local(ctx context.Context, before time.Time, limit int) ([]OldSegment, error) {
	rows, err := s.db.QueryContext(ctx, "select camera_id, path, start_ms, size, archived from segments where archived = 0 and end_ms < ? order by start_ms limit ?", before.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	return scanOld(rows)
}

// Archived notes that a file is on the NAS now.
func (s *Store) Archived(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, "update segments set archived = 1 where path = ?", path)
	return err
}

// ArchiveBytes says how much is on the NAS.
func (s *Store) ArchiveBytes(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "select coalesce(sum(size), 0) from segments where archived = 1").Scan(&n)
	return n, err
}

func (s *Store) oldest(ctx context.Context, cameraID string, before time.Time, limit, archived int) ([]OldSegment, error) {
	limitMs := int64(1<<62 - 1)
	if !before.IsZero() {
		limitMs = before.UnixMilli()
	}
	rows, err := s.db.QueryContext(ctx, `select camera_id, path, start_ms, size, archived from segments s
		where (?1 = '' or camera_id = ?1) and end_ms < ?2 and (?4 < 0 or archived = ?4) and not exists (select 1 from events e
			where e.camera_id = s.camera_id and e.starred = 1 and e.start_ms - 60000 < s.end_ms
			and coalesce(e.end_ms, e.start_ms) + 60000 > s.start_ms)
		order by start_ms limit ?3`, cameraID, limitMs, limit, archived)
	if err != nil {
		return nil, err
	}
	return scanOld(rows)
}

func scanOld(rows *sql.Rows) ([]OldSegment, error) {
	defer rows.Close()
	var list []OldSegment
	for rows.Next() {
		var o OldSegment
		var start int64
		if err := rows.Scan(&o.CameraID, &o.Path, &start, &o.Size, &o.Archived); err != nil {
			return nil, err
		}
		o.Start = time.UnixMilli(start).UTC()
		list = append(list, o)
	}
	return list, rows.Err()
}

// ForgetSegments removes files from the index. Delete the files first: a file without a line in the
// index is found again at the next start, but a line without a file is a broken recording.
func (s *Store) ForgetSegments(ctx context.Context, list []OldSegment) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, o := range list {
			if _, err := tx.ExecContext(ctx, "delete from segments where path = ?", o.Path); err != nil {
				return err
			}
		}
		return nil
	})
}

// HasSegment says if a file is in the index, and if the index says that it is on the NAS.
func (s *Store) HasSegment(ctx context.Context, path string) (known, archived bool, err error) {
	err = s.db.QueryRowContext(ctx, "select archived from segments where path = ?", path).Scan(&archived)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	return err == nil, archived, err
}

// HasRecording says if a file has this moment, or one very near.
func (s *Store) HasRecording(ctx context.Context, cameraID string, at time.Time) (bool, error) {
	var yes bool
	err := s.db.QueryRowContext(ctx, "select exists (select 1 from segments where camera_id = ? and start_ms < ? and start_ms > ? and end_ms > ?)",
		cameraID, at.UnixMilli()+1000, at.Add(-24*time.Hour).UnixMilli(), at.UnixMilli()-1000).Scan(&yes)
	return yes, err
}

// NextSegment finds the start of the first file that has something after a moment.
func (s *Store) NextSegment(ctx context.Context, cameraID string, at time.Time) (time.Time, error) {
	var start int64
	// A file is much shorter than a day. That makes the search short.
	err := s.db.QueryRowContext(ctx, "select start_ms from segments where camera_id = ? and start_ms > ? and end_ms > ? order by start_ms limit 1",
		cameraID, at.Add(-24*time.Hour).UnixMilli(), at.UnixMilli()).Scan(&start)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	return time.UnixMilli(start).UTC(), err
}

// HasSegments says if a camera has something between two moments.
func (s *Store) HasSegments(ctx context.Context, cameraID string, from, to time.Time) (bool, error) {
	start, err := s.NextSegment(ctx, cameraID, from)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil && start.Before(to), err
}
