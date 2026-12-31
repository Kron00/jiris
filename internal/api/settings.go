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
	return s, err
}

func withoutSecrets(s model.Settings) model.Settings {
	s.Remote.TunnelToken = ""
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

func (a *Server) updateSettings(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var saved model.Settings
	err := a.Store.Edit(r.Context(), s.Actor(), "updateSettings", store.Settings, boxID, func(now json.RawMessage) (any, error) {
		saved = model.NewSettings(a.BoxName)
		if now != nil {
			if err := json.Unmarshal(now, &saved); err != nil {
				return nil, err
			}
		}
		if err := read(r, &saved); err != nil {
			return nil, err
		}
		return saved, saved.Check()
	})
	if err != nil {
		return err
	}
	if err := a.ApplySettings(saved); err != nil {
		return err
	}
	a.Events.Send("settings.changed", "", map[string]string{"kind": store.Settings, "id": boxID})
	return reply(w, 200, withoutSecrets(saved))
}

// ApplySettings makes the rest of the system use the settings.
func (a *Server) ApplySettings(s model.Settings) error {
	if a.Apply == nil {
		return nil
	}
	return a.Apply(s)
}
