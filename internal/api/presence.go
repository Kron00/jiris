package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/alert"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

type muteResponse struct {
	CameraID string    `json:"camera_id"`
	Until    time.Time `json:"until"`
}

type notificationsResponse struct {
	QuietWhenHome bool                `json:"quiet_when_home"`
	Night         *model.NightWindow  `json:"night"`
	Mutes         []muteResponse      `json:"mutes"`
	Home          *model.HomeSettings `json:"home"`
	PhoneState    string              `json:"phone_state"`
	SomebodyHome  *bool               `json:"somebody_home"`
}

type presenceResponse struct {
	State  string    `json:"state"`
	At     time.Time `json:"at"`
	SeenAt time.Time `json:"seen_at"`
}

func (a *Server) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Server) isPresenceTrusted(p store.Presence, now time.Time) bool {
	if a.Alerts != nil {
		return a.Alerts.IsPresenceTrusted(p, now)
	}
	return p.State == "home" && now.Sub(p.SeenAt) < alert.HomeTrustWindow
}

func (a *Server) buildNotifications(ctx context.Context, s *access.Session) (notificationsResponse, error) {
	prefs := model.NewNotificationPrefs()
	if err := a.Store.Get(ctx, store.Notifications, s.User.ID, &prefs); err != nil && !errors.Is(err, store.ErrNotFound) {
		return notificationsResponse{}, err
	}
	now := a.now()
	rawMutes, err := a.Store.Mutes(ctx, s.User.ID, now)
	if err != nil {
		return notificationsResponse{}, err
	}
	cameras, err := store.List[model.Camera](ctx, a.Store, store.Cameras)
	if err != nil {
		return notificationsResponse{}, err
	}
	existingCameras := make(map[string]bool, len(cameras))
	for _, c := range cameras {
		existingCameras[c.ID] = true
	}
	mutes := []muteResponse{}
	for _, m := range rawMutes {
		if existingCameras[m.CameraID] && s.Sees(m.CameraID) {
			mutes = append(mutes, muteResponse{CameraID: m.CameraID, Until: m.Until})
		}
	}

	resp := notificationsResponse{
		QuietWhenHome: prefs.QuietWhenHome,
		Night:         prefs.Night,
		Mutes:         mutes,
		PhoneState:    "unknown",
	}
	if !s.Agent {
		if p, err := a.Store.Presence(ctx, s.User.ID); err == nil && p.TokenID == s.TokenID {
			switch p.State {
			case "home":
				if a.isPresenceTrusted(p, now) {
					resp.PhoneState = "home"
				}
			case "away":
				resp.PhoneState = "away"
			}
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return notificationsResponse{}, err
		}

		// home and somebody_home are returned ONLY to phone tokens of unrestricted household users.
		if s.User.CameraIDs == nil {
			settings, err := a.Settings(ctx)
			if err != nil {
				return notificationsResponse{}, err
			}
			resp.Home = settings.Home

			users, err := store.List[model.User](ctx, a.Store, store.Users)
			if err != nil {
				return notificationsResponse{}, err
			}
			unrestricted := make(map[string]bool, len(users))
			for _, u := range users {
				if u.CameraIDs == nil {
					unrestricted[u.ID] = true
				}
			}
			allPres, err := a.Store.AllPresence(ctx)
			if err != nil {
				return notificationsResponse{}, err
			}
			somebody := false
			for _, p := range allPres {
				if unrestricted[p.UserID] && a.isPresenceTrusted(p, now) {
					somebody = true
					break
				}
			}
			resp.SomebodyHome = &somebody
		}
	}
	return resp, nil
}

func (a *Server) getNotifications(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	resp, err := a.buildNotifications(r.Context(), s)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, resp)
}

func (a *Server) updateNotifications(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	err = a.Store.Edit(r.Context(), s.Actor(), "updateNotifications", store.Notifications, s.User.ID, func(now json.RawMessage) (any, error) {
		saved := model.NewNotificationPrefs()
		if now != nil {
			if err := json.Unmarshal(now, &saved); err != nil {
				return nil, err
			}
		}
		var invalid *model.Invalid
		if err := model.Patch(&saved, body); err != nil && !errors.As(err, &invalid) {
			return nil, fail(http.StatusUnprocessableEntity, "invalid", strings.TrimPrefix(err.Error(), "json: "))
		} else if err != nil {
			return nil, err
		}
		return saved, saved.Check()
	})
	if err != nil {
		return err
	}
	resp, err := a.buildNotifications(r.Context(), s)
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, resp)
}

func (a *Server) setPresence(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	if s.Agent {
		return model.ErrForbidden
	}
	var in struct {
		State  string    `json:"state"`
		Source string    `json:"source"`
		At     time.Time `json:"at"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	switch in.State {
	case "home", "away", "unknown":
	default:
		return &model.Invalid{Code: "invalid", Field: "state", Message: "use home, away or unknown"}
	}
	switch in.Source {
	case "app", "fence", "lan":
	default:
		return &model.Invalid{Code: "invalid", Field: "source", Message: "use app, fence or lan"}
	}
	if in.At.IsZero() {
		return &model.Invalid{Code: "invalid", Field: "at", Message: "use a time such as 2027-01-01T12:00:00Z"}
	}
	if in.Source == "lan" {
		if in.State != "home" {
			return &model.Invalid{Code: "invalid", Field: "state", Message: "lan presence must report home"}
		}
		if !a.isLocalLAN(r) {
			return fail(http.StatusForbidden, "not_local", "lan presence requires a direct connection on the local network")
		}
	}
	now := a.now()
	saved, prevState, _, err := a.Store.PutPresence(r.Context(), s.User.ID, s.TokenID, in.State, in.Source, in.At, now)
	if errors.Is(err, store.ErrOtherPhone) {
		return fail(http.StatusConflict, "other_phone", "another phone reports presence for this user")
	}
	if errors.Is(err, store.ErrStale) {
		return fail(http.StatusConflict, "stale", "presence timestamp is older than the last accepted update")
	}
	if err != nil {
		return err
	}
	if a.Alerts != nil {
		a.Alerts.OnPresenceUpdate(s.User.ID, s.TokenID, prevState, saved.State, in.Source, now)
	}
	return reply(w, http.StatusOK, presenceResponse{
		State:  saved.State,
		At:     saved.PhoneAt,
		SeenAt: saved.SeenAt,
	})
}

func (a *Server) deletePresence(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	if s.Agent {
		return model.ErrForbidden
	}
	deleted, err := a.Store.DeletePresence(r.Context(), s.User.ID, s.TokenID)
	if err != nil {
		return err
	}
	if deleted && a.Alerts != nil {
		a.Alerts.OnPresenceDelete(s.User.ID)
	}
	return none(w)
}

func (a *Server) muteCamera(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	var c model.Camera
	if err := a.Store.Get(r.Context(), store.Cameras, id, &c); err != nil {
		return err
	}
	var in struct {
		Minutes int `json:"minutes"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	if in.Minutes < 1 || in.Minutes > 1440 {
		return &model.Invalid{Code: "invalid", Field: "minutes", Message: "use a number from 1 to 1440"}
	}
	until := a.now().UTC().Add(time.Duration(in.Minutes) * time.Minute)
	if err := a.Store.SetMute(r.Context(), s.User.ID, id, until); err != nil {
		return err
	}
	return reply(w, http.StatusOK, muteResponse{CameraID: id, Until: until})
}

func (a *Server) unmuteCamera(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	var c model.Camera
	if err := a.Store.Get(r.Context(), store.Cameras, id, &c); err != nil {
		return err
	}
	if err := a.Store.DeleteMute(r.Context(), s.User.ID, id); err != nil {
		return err
	}
	return none(w)
}
