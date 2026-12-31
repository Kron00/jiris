package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"

	"github.com/Kron00/jiris/internal/alert"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

// The names of the two alerts that a new box has. The words are Gemini Neon's, see AGENTS.md.
const (
	PeopleRule = "People"
	HealthRule = "System health"
)

var installer = store.Actor{Name: "installer"}

// First sets up a new box: the default alert, and what the stick brought in the file at path. That file
// has the fields of Settings, and it can also have detection, cameras, profiles and alert_rules, each as
// the API takes them. A camera in it can have an ID of its own, so that profiles and rules can name it.
func (a *Server) First(ctx context.Context, path string) error {
	text, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if err := a.setup(ctx, text); err != nil {
			// A box with a wrong file still has to work, so that somebody can sign in and repair it.
			slog.Error("the settings of the stick are not valid", "error", err)
			if err := os.Rename(path, path+".wrong"); err != nil {
				return err
			}
		} else if err := os.Remove(path); err != nil { // it has passwords
			return err
		}
	}
	done := false
	if err := a.Store.State(ctx, "first", &done); err != nil || done {
		return err
	}
	rules, err := store.List[model.AlertRule](ctx, a.Store, store.AlertRules)
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		people, health := model.NewAlertRule(store.NewID()), model.NewAlertRule(store.NewID())
		people.Name, people.Labels, people.Actions = PeopleRule, []string{"person"}, []model.Action{{Kind: "push"}}
		// Each problem is reported once, so two at the same time must both get out.
		health.Name, health.Labels, health.Actions, health.CooldownSeconds = HealthRule, alert.Problems, []model.Action{{Kind: "push"}}, 0
		for _, rule := range []model.AlertRule{people, health} {
			if err := a.Store.Create(ctx, installer, "createAlertRule", store.AlertRules, rule.ID, rule); err != nil {
				return err
			}
		}
	}
	return a.Store.SetState(ctx, "first", true)
}

var ownID = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

func (a *Server) setup(ctx context.Context, text []byte) error {
	var file map[string]json.RawMessage
	if err := json.Unmarshal(text, &file); err != nil {
		return err
	}
	var lists struct {
		Detection  json.RawMessage   `json:"detection"`
		Cameras    []json.RawMessage `json:"cameras"`
		Profiles   []json.RawMessage `json:"profiles"`
		AlertRules []json.RawMessage `json:"alert_rules"`
	}
	if err := json.Unmarshal(text, &lists); err != nil {
		return err
	}
	// First check all of it, then save.
	type thing struct {
		kind, id, operation string
		value               any
	}
	var things []thing
	add := func(kind, id, operation string, v any, change json.RawMessage, check func() error) (err error) {
		defer func() {
			if err != nil && kind != store.Settings { // say which one of the list
				var named struct{ Name string }
				json.Unmarshal(change, &named)
				err = fmt.Errorf("%q: %w", named.Name, err)
			}
		}()
		if err := model.Patch(v, change); err != nil {
			return fmt.Errorf("%s: %w", kind, err)
		}
		if id == "" {
			var named struct{ ID string }
			json.Unmarshal(change, &named)
			if id = named.ID; id == "" {
				id = store.NewID()
			} else if !ownID.MatchString(id) {
				return fmt.Errorf("%s: an id has small letters, digits and -", kind)
			}
			if err := setID(v, id); err != nil {
				return err
			}
		}
		if err := check(); err != nil {
			return fmt.Errorf("%s: %w", kind, err)
		}
		things = append(things, thing{kind, id, operation, v})
		return nil
	}
	for _, name := range []string{"detection", "cameras", "profiles", "alert_rules"} {
		delete(file, name)
	}
	rest, err := json.Marshal(file)
	if err != nil {
		return err
	}
	settings := model.NewSettings(a.BoxName)
	if err := add(store.Settings, boxID, "updateSettings", &settings, rest, settings.Check); err != nil {
		return err
	}
	if lists.Detection != nil {
		d := model.NewDetectionSettings()
		if err := add(store.Settings, detectionID, "updateDetectionSettings", &d, lists.Detection, d.Check); err != nil {
			return err
		}
	}
	for _, text := range lists.Cameras {
		c := checkedCamera{model.NewCamera("")}
		if err := add(store.Cameras, "", "createCamera", &c, text, c.Check); err != nil {
			return err
		}
	}
	for _, text := range lists.Profiles {
		p := model.Profile{}
		if err := add(store.Profiles, "", "createProfile", &p, text, p.Check); err != nil {
			return err
		}
	}
	for _, text := range lists.AlertRules {
		rule := model.NewAlertRule("")
		if err := add(store.AlertRules, "", "createAlertRule", &rule, text, rule.Check); err != nil {
			return err
		}
	}
	for _, t := range things {
		err := a.Store.Edit(ctx, installer, t.operation, t.kind, t.id, func(json.RawMessage) (any, error) { return t.value, nil })
		if err != nil {
			return err
		}
	}
	slog.Info("took the settings of the stick", "cameras", len(lists.Cameras), "profiles", len(lists.Profiles), "alert_rules", len(lists.AlertRules))
	return nil
}
