package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

// boxID is the ID of the one settings object.
const boxID = "box"

// Settings are those of the owner, or the defaults.
func (a *Server) Settings(ctx context.Context) (model.Settings, error) {
	s := model.NewSettings(a.BoxName)
	err := a.Store.Get(ctx, store.Settings, boxID, &s)
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	if s.Display.Mode == "" {
		s.Display.Mode = "off"
	}
	return s, err
}

func withoutSecrets(s model.Settings) model.Settings {
	s.Remote.TunnelToken = ""
	if s.Storage.Archive != nil {
		copy := *s.Storage.Archive
		copy.Password, s.Storage.Archive = "", &copy
	}
	if s.Push != nil {
		copy := *s.Push
		copy.Key, s.Push = "", &copy
	}
	if s.Email != nil {
		copy := *s.Email
		copy.Password, s.Email = "", &copy
	}
	if s.MQTT != nil {
		copy := *s.MQTT
		copy.Password, s.MQTT = "", &copy
	}
	return s
}

func (a *Server) getSettings(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	s, err := a.Settings(r.Context())
	if err != nil {
		return err
	}
	return reply(w, 200, withoutSecrets(s))
}

// getAppSite tells Apple that the iOS app and this address belong together. Only then do iCloud Passwords, 1Password
// and the others offer in the app what they keep for the address. Apple asks from the internet, without a token.
func (a *Server) getAppSite(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	s, err := a.Settings(r.Context())
	if err != nil {
		return err
	}
	if s.Push == nil {
		return fail(http.StatusNotFound, "not_found", "there is nothing at this address")
	}
	type apps struct {
		Apps []string `json:"apps"`
	}
	return reply(w, 200, map[string]apps{"webcredentials": {[]string{s.Push.TeamID + "." + s.Push.Topic}}})
}

func (a *Server) updateSettings(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var saved model.Settings
	err := a.Store.Edit(r.Context(), s.Actor(), "updateSettings", store.Settings, boxID, func(now json.RawMessage) (any, error) {
		saved = model.NewSettings(a.BoxName)
		if now != nil {
			if err := json.Unmarshal(now, &saved); err != nil {
				return nil, err
			}
		}
		if err := patch(r, &saved); err != nil {
			return nil, err
		}
		return saved, saved.Check()
	})
	if err != nil {
		return err
	}
	if err := a.changed(r.Context(), store.Settings, boxID); err != nil {
		return err
	}
	return reply(w, 200, withoutSecrets(saved))
}

// ApplySettings makes the rest of the system use the settings.
func (a *Server) ApplySettings(s model.Settings) error {
	if a.Apply == nil {
		return nil
	}
	return a.Apply(s)
}
