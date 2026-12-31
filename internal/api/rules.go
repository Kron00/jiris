package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

const profileState = "profile"

// Refresh makes the recorder and the watcher use every camera as the active profile wants it.
// Call it after a change, and each minute for the schedule.
func (a *Server) Refresh(ctx context.Context) error {
	a.refreshing.Lock()
	defer a.refreshing.Unlock()
	settings, err := a.Settings(ctx)
	if err != nil {
		return err
	}
	list, err := store.List[model.Camera](ctx, a.Store, store.Cameras)
	if err != nil {
		return err
	}
	profiles, err := store.List[model.Profile](ctx, a.Store, store.Profiles)
	if err != nil {
		return err
	}
	var hand model.ActiveProfile
	if err := a.Store.State(ctx, profileState, &hand); err != nil {
		return err
	}
	zone, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		zone = time.UTC
	}
	active, _ := hand.Active(profiles, time.Now().In(zone))
	var change map[string]json.RawMessage
	for _, p := range profiles {
		if p.ID == active {
			change = p.CameraOverrides
		}
	}
	now := map[string]bool{}
	for _, c := range list {
		if more, ok := change[c.ID]; ok {
			changed := c
			if err := changed.Override(more); err != nil {
				slog.Error("a profile does not fit a camera", "camera", c.ID, "error", err) // recording goes on without it
			} else {
				c = changed
			}
		}
		now[c.ID] = true
		a.Cameras.Apply(c)
		if a.Watcher != nil {
			a.Watcher.Apply(c)
		}
	}
	for id := range a.applied {
		if !now[id] {
			a.Cameras.Remove(id)
			if a.Watcher != nil {
				a.Watcher.Remove(id)
			}
		}
	}
	a.applied = now
	if old := a.active.Swap(&active); old != nil && *old != active {
		slog.Info("another profile is active", "profile", active)
		a.Events.Send("settings.changed", "", map[string]string{"kind": store.Profiles, "id": active})
	}
	return nil
}

// Profile is the ID of the active one, or "".
func (a *Server) Profile() string {
	if id := a.active.Load(); id != nil {
		return *id
	}
	return ""
}

type publicProfile struct {
	model.Profile
	Active bool `json:"active"`
}

func (a *Server) profile(p model.Profile, s *access.Session) publicProfile {
	if p.Schedule == nil {
		p.Schedule = model.Schedule{}
	}
	if !s.Can("admin") || p.CameraOverrides == nil {
		p.CameraOverrides = map[string]json.RawMessage{}
	}
	return publicProfile{p, p.ID == a.Profile()}
}

func (a *Server) listProfiles(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	all, err := store.List[model.Profile](r.Context(), a.Store, store.Profiles)
	if err != nil {
		return err
	}
	list := make([]publicProfile, len(all))
	for i, p := range all {
		list[i] = a.profile(p, s)
	}
	return reply(w, 200, list)
}

// create and update are the same for every kind of object that has an ID and a Check.
type checked[T any] interface {
	*T
	Check() error
}

func create[T any, P checked[T]](a *Server, r *http.Request, s *access.Session, operation, kind, id string, v T) (T, error) {
	if err := patch(r, &v); err != nil {
		return v, err
	}
	if err := setID(&v, id); err != nil {
		return v, err
	}
	if err := P(&v).Check(); err != nil {
		return v, err
	}
	if err := a.Store.Create(r.Context(), s.Actor(), operation, kind, id, v); err != nil {
		return v, err
	}
	return v, a.changed(r.Context(), kind, id)
}

func update[T any, P checked[T]](a *Server, r *http.Request, s *access.Session, operation, kind string) (T, error) {
	var saved T
	id := r.PathValue("id")
	err := edit(r.Context(), a.Store, s.Actor(), operation, kind, id, func(v *T) error {
		if err := patch(r, v); err != nil {
			return err
		}
		if err := setID(v, id); err != nil {
			return err
		}
		err := P(v).Check()
		saved = *v
		return err
	})
	if err != nil {
		return saved, err
	}
	return saved, a.changed(r.Context(), kind, id)
}

// setID makes sure that nobody changes an ID with a patch.
func setID(v any, id string) error {
	text, err := json.Marshal(map[string]string{"id": id})
	if err != nil {
		return err
	}
	return model.Patch(v, text)
}

// changed makes the box use a setting that was saved, and tells the apps.
func (a *Server) changed(ctx context.Context, kind, id string) error {
	ctx = context.WithoutCancel(ctx) // it is saved, so it has to count, also when the app went away
	var err error
	if kind == store.Settings {
		var settings model.Settings
		if settings, err = a.Settings(ctx); err == nil {
			err = a.ApplySettings(settings)
		}
		if a.Detector != nil {
			a.Detector.Configure()
		}
	}
	about := ""
	if kind == store.Cameras {
		about = id // only for those who may see it
	}
	err = errors.Join(err, a.Refresh(ctx))
	a.Events.Send("settings.changed", about, map[string]string{"kind": kind, "id": id})
	return err
}

func (a *Server) createProfile(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	p, err := create(a, r, s, "createProfile", store.Profiles, store.NewID(), model.Profile{})
	if err != nil {
		return err
	}
	return reply(w, 201, a.profile(p, s))
}

func (a *Server) updateProfile(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	p, err := update[model.Profile](a, r, s, "updateProfile", store.Profiles)
	if err != nil {
		return err
	}
	return reply(w, 200, a.profile(p, s))
}

func (a *Server) deleteProfile(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	return a.removeObject(w, r, s, "deleteProfile", store.Profiles)
}

func (a *Server) removeObject(w http.ResponseWriter, r *http.Request, s *access.Session, operation, kind string) error {
	id := r.PathValue("id")
	if err := a.remove(r.Context(), s, operation, kind, id); err != nil {
		return err
	}
	if err := a.changed(r.Context(), kind, id); err != nil {
		return err
	}
	return none(w)
}

func (a *Server) activateProfile(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in struct {
		Until *time.Time `json:"until"`
	}
	if r.ContentLength != 0 {
		if err := read(r, &in); err != nil {
			return err
		}
	}
	if in.Until != nil && in.Until.Before(time.Now()) {
		return &model.Invalid{Code: "invalid", Field: "until", Message: "use a time that is still to come"}
	}
	var p model.Profile
	if err := a.Store.Get(r.Context(), store.Profiles, r.PathValue("id"), &p); err != nil {
		return err
	}
	settings, err := a.Settings(r.Context())
	if err != nil {
		return err
	}
	profiles, err := store.List[model.Profile](r.Context(), a.Store, store.Profiles)
	if err != nil {
		return err
	}
	zone, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		zone = time.UTC
	}
	_, scheduled := model.ActiveProfile{}.Active(profiles, time.Now().In(zone))
	if err := a.Store.SetState(r.Context(), profileState, model.ActiveProfile{ID: p.ID, Until: in.Until, Scheduled: scheduled}); err != nil {
		return err
	}
	slog.Info("somebody chose a profile", "profile", p.ID, "by", s.Name)
	if err := a.Refresh(context.WithoutCancel(r.Context())); err != nil {
		return err
	}
	return none(w)
}

// --- alert rules

func (a *Server) listAlertRules(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	list, err := store.List[model.AlertRule](r.Context(), a.Store, store.AlertRules)
	if err != nil {
		return err
	}
	return reply(w, 200, list)
}

func (a *Server) createAlertRule(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := store.NewID()
	rule, err := create(a, r, s, "createAlertRule", store.AlertRules, id, model.NewAlertRule(id))
	if err != nil {
		return err
	}
	return reply(w, 201, rule)
}

func (a *Server) updateAlertRule(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	rule, err := update[model.AlertRule](a, r, s, "updateAlertRule", store.AlertRules)
	if err != nil {
		return err
	}
	return reply(w, 200, rule)
}

func (a *Server) deleteAlertRule(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	return a.removeObject(w, r, s, "deleteAlertRule", store.AlertRules)
}

func (a *Server) testAlertRule(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	var rule model.AlertRule
	if err := a.Store.Get(r.Context(), store.AlertRules, r.PathValue("id"), &rule); err != nil {
		return err
	}
	camera := ""
	if len(rule.CameraIDs) > 0 {
		camera = rule.CameraIDs[0]
	} else if list, err := store.List[model.Camera](r.Context(), a.Store, store.Cameras); err == nil && len(list) > 0 {
		camera = list[0].ID
	}
	results, err := a.Alerts.Test(r.Context(), rule, camera)
	if err != nil {
		return err
	}
	return reply(w, 200, results)
}
