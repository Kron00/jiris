package api

import (
	"context"
	"errors"
	"time"

	"github.com/Kron00/jiris/internal/store"
)

// alertAfter is how long something must be wrong before somebody hears of it. Cameras restart now and then.
const alertAfter = 2 * time.Minute

// Tidy is the work of each minute.
func (a *Server) Tidy(ctx context.Context) error {
	errs := []error{a.Refresh(ctx)}
	settings, err := a.Settings(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	errs = append(errs, a.Cameras.Clean(ctx, settings.Storage.KeepFreePercent, settings.Storage.DefaultKeepDays, a.Cameras.Used), a.forgetEvents(ctx), a.reportProblems(ctx),
		a.Store.PruneMutes(ctx, a.now()),
		a.Strips.Clean(func(id string, from, to time.Time) (bool, error) { return a.Store.HasSegments(ctx, id, from, to) }))
	return errors.Join(errs...)
}

// forgetEvents deletes events whose recording is gone.
func (a *Server) forgetEvents(ctx context.Context) error {
	for {
		old, err := a.Store.OldEvents(ctx, 200)
		if err != nil {
			return err
		}
		for _, id := range old {
			if err := a.Store.DeleteEvent(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			a.Watcher.Forget(id)
		}
		if len(old) < 200 {
			break
		}
	}
	first, err := a.Store.Oldest(ctx, "", time.Time{}, 1)
	if err != nil || len(first) == 0 {
		return err
	}
	return a.Store.ForgetMotion(ctx, first[0].Start.Add(-24*time.Hour))
}

// reportProblems starts an alert once for each new problem.
func (a *Server) reportProblems(ctx context.Context) error {
	problems, err := a.Problems(ctx)
	if err != nil {
		return err
	}
	now := map[string]bool{}
	for _, p := range problems {
		if p.Code == "no_detector" || time.Since(p.Since) < alertAfter {
			continue
		}
		key := p.Code + "/" + p.CameraID
		now[key] = true
		if !a.reported[key] {
			a.Alerts.Problem(p.Code, p.CameraID)
		}
	}
	a.reported = now
	return nil
}
