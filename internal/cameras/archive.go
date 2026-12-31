package cameras

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/Kron00/jiris/internal/archive"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/record"
	"github.com/Kron00/jiris/internal/store"
)

// File opens a recording, on the disk of this PC or on the NAS.
func (m *Manager) File(ctx context.Context, seg record.Segment) (archive.File, error) {
	if !seg.Archived {
		file, err := os.Open(filepath.Join(m.Folder, seg.Path))
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, os.ErrNotExist) || m.Archive == nil {
			return nil, err
		}
		// It may have moved since somebody looked into the index.
	}
	if m.Archive == nil {
		return nil, archive.ErrOff
	}
	return m.Archive.Open(ctx, seg.Path)
}

func (m *Manager) removeArchived(ctx context.Context, path string) error {
	if m.Archive == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err := m.Archive.Remove(ctx, path)
	if errors.Is(err, archive.ErrOff) { // the owner took the NAS away. Its files are theirs now
		return nil
	}
	return err
}

// room is how much of the disk, in percent, stays free of files that the NAS could have. Without it a
// disk that is too small for after_hours would lose the oldest recordings instead of moving them.
const room = 5

// Move takes recordings to the NAS that are old enough, and more when the disk gets full. It is apart
// from recording, and from cleaning, because a NAS can be slow.
func (m *Manager) Move(ctx context.Context, settings model.StorageSettings, used func() (float64, error)) error {
	if settings.Archive == nil || m.Archive == nil {
		return nil
	}
	for ctx.Err() == nil {
		before := time.Now().Add(-time.Duration(settings.Archive.AfterHours) * time.Hour)
		if percent, err := used(); err != nil {
			return err
		} else if percent > float64(100-settings.KeepFreePercent-room) {
			before = time.Now()
		}
		list, err := m.Store.Local(ctx, before, 10)
		if err != nil || len(list) == 0 {
			return errors.Join(err, m.cleanArchive(ctx, settings.Archive))
		}
		for _, old := range list {
			started := time.Now()
			if err := m.move(ctx, old); err != nil {
				return err
			}
			select { // recording needs the disk more
			case <-time.After(time.Since(started) / 2):
			case <-ctx.Done():
				return nil
			}
		}
	}
	return nil
}

func (m *Manager) move(ctx context.Context, old store.OldSegment) error {
	path := filepath.Join(m.Folder, old.Path)
	copying, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := m.Archive.Put(copying, old.Path, path); errors.Is(err, os.ErrNotExist) {
		if _, gone := os.Stat(path); errors.Is(gone, os.ErrNotExist) {
			return nil // it was deleted meanwhile, and so is its line in the index
		}
		return err
	} else if err != nil {
		return err
	}
	// First the index, then the file: a power cut in between leaves a file too many, and repair finds it.
	if err := m.Store.Archived(ctx, old.Path); err != nil {
		return err
	}
	return m.remove(ctx, store.OldSegment{Path: old.Path})
}

func (m *Manager) cleanArchive(ctx context.Context, settings *model.ArchiveSettings) error {
	if settings.MaxGB == nil {
		return nil
	}
	size, err := m.Store.ArchiveBytes(ctx)
	for limit := int64(*settings.MaxGB) * 1_000_000_000; err == nil && size > limit; {
		var old []store.OldSegment
		if old, err = m.Store.OldestIn(ctx, true, "", time.Time{}, 1); err != nil || len(old) == 0 {
			break
		}
		size -= old[0].Size
		err = m.delete(ctx, old)
	}
	return err
}

// RunArchive moves recordings until ctx ends.
func (m *Manager) RunArchive(ctx context.Context, settings func(context.Context) (model.StorageSettings, error)) {
	for clock := time.NewTicker(time.Minute); ; {
		if s, err := settings(ctx); err == nil {
			if err := m.Move(ctx, s, m.Used); err != nil && ctx.Err() == nil {
				slog.Warn("recordings stay on this PC for now", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			clock.Stop()
			return
		case <-clock.C:
		}
	}
}
