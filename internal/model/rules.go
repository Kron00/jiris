package model

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

var days = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Slot is a time of the week. When To is not later than From, it ends on the next day.
type Slot struct {
	Days []string `json:"days"`
	From string   `json:"from"`
	To   string   `json:"to"`
}

type Schedule []Slot

func clock(text string) (time.Duration, error) {
	t, err := time.Parse("15:04", text)
	if err != nil {
		return 0, err
	}
	return time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute, nil
}

func (s Schedule) check(field string) error {
	for i, slot := range s {
		if len(slot.Days) == 0 {
			return invalid(fmt.Sprintf("%s.%d.days", field, i), "name one day or more")
		}
		for _, day := range slot.Days {
			if !slices.Contains(days, day) {
				return invalid(fmt.Sprintf("%s.%d.days", field, i), "use mon, tue, wed, thu, fri, sat, sun")
			}
		}
		if _, err := clock(slot.From); err != nil {
			return invalid(fmt.Sprintf("%s.%d.from", field, i), "use a time such as 22:00")
		}
		if _, err := clock(slot.To); err != nil {
			return invalid(fmt.Sprintf("%s.%d.to", field, i), "use a time such as 06:00")
		}
	}
	return nil
}

// Has says if a moment is in the schedule. now has the time zone of the box.
func (s Schedule) Has(now time.Time) bool {
	at := time.Duration(now.Hour())*time.Hour + time.Duration(now.Minute())*time.Minute + time.Duration(now.Second())*time.Second
	today, yesterday := days[now.Weekday()], days[(now.Weekday()+6)%7]
	for _, slot := range s {
		from, err1 := clock(slot.From)
		to, err2 := clock(slot.To)
		if err1 != nil || err2 != nil {
			continue
		}
		if from < to {
			if slices.Contains(slot.Days, today) && at >= from && at < to {
				return true
			}
		} else if slices.Contains(slot.Days, today) && at >= from || slices.Contains(slot.Days, yesterday) && at < to {
			return true
		}
	}
	return false
}

// Profile is a mode of the house, such as away or night. It changes some settings of cameras.
type Profile struct {
	ID              string                     `json:"id"`
	Name            string                     `json:"name"`
	Schedule        Schedule                   `json:"schedule"`
	CameraOverrides map[string]json.RawMessage `json:"camera_overrides"`
}

func (p *Profile) Check() error {
	p.Name = strings.TrimSpace(p.Name)
	if n := len([]rune(p.Name)); n < 1 || n > 60 {
		return invalid("name", "a name has 1 to 60 characters")
	}
	for id, change := range p.CameraOverrides {
		c := NewCamera(id)
		c.Name, c.Main.URL = "x", "rtsp://192.0.2.1/"
		if err := c.Override(change); err != nil {
			return invalid("camera_overrides."+id, "%v", err)
		}
	}
	return p.Schedule.check("schedule")
}

// Override changes the fields that a profile names. The connection stays: it is the same camera.
func (c *Camera) Override(change json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(change, &fields); err != nil {
		return err
	}
	for field := range fields {
		if !slices.Contains([]string{"enabled", "audio", "record", "motion", "detect", "zones"}, field) {
			return fmt.Errorf("a profile cannot change %s", field)
		}
	}
	if err := Patch(c, change); err != nil {
		return err
	}
	return c.Check(func() string { return "zone" })
}

// ActiveProfile is what somebody chose by hand.
type ActiveProfile struct {
	ID    string     `json:"id"`
	Until *time.Time `json:"until"`
	// Scheduled is the profile that the schedule wanted then. Without Until, the choice holds until
	// the schedule wants another one.
	Scheduled string `json:"scheduled"`
}

// Active says which profile counts now. It can be "".
func (a ActiveProfile) Active(profiles []Profile, now time.Time) (active, scheduled string) {
	exists := a.ID == ""
	for _, p := range profiles {
		if scheduled == "" && p.Schedule.Has(now) {
			scheduled = p.ID
		}
		exists = exists || p.ID == a.ID
	}
	if a.ID != "" && exists && (a.Until != nil && now.Before(*a.Until) || a.Until == nil && a.Scheduled == scheduled) {
		return a.ID, scheduled
	}
	return scheduled, scheduled
}

// Action is what an alert does.
type Action struct {
	Kind     string   `json:"kind"`
	UserIDs  []string `json:"user_ids"` // push: nil means everybody who may see the camera
	To       []string `json:"to,omitempty"`
	URL      string   `json:"url,omitempty"`
	Method   string   `json:"method,omitempty"`
	Topic    string   `json:"topic,omitempty"`
	CameraID string   `json:"camera_id,omitempty"`
	PresetID string   `json:"preset_id,omitempty"`
	Picture  *bool    `json:"picture,omitempty"`
}

// AlertRule says which events somebody wants to hear about. nil lists mean all.
type AlertRule struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Enabled         bool     `json:"enabled"`
	CameraIDs       []string `json:"camera_ids"`
	Labels          []string `json:"labels"`
	ZoneNames       []string `json:"zone_names"`
	ProfileIDs      []string `json:"profile_ids"`
	Schedule        Schedule `json:"schedule"`
	MinScore        float64  `json:"min_score"`
	CooldownSeconds int      `json:"cooldown_seconds"`
	Actions         []Action `json:"actions"`
}

func NewAlertRule(id string) AlertRule {
	return AlertRule{ID: id, Enabled: true, CooldownSeconds: 60, Actions: []Action{}}
}

func (r *AlertRule) Check() error {
	r.Name = strings.TrimSpace(r.Name)
	if n := len([]rune(r.Name)); n < 1 || n > 60 {
		return invalid("name", "a name has 1 to 60 characters")
	}
	if err := between("cooldown_seconds", r.CooldownSeconds, 0, 86400); err != nil {
		return err
	}
	if len(r.Actions) == 0 {
		return invalid("actions", "an alert needs an action")
	}
	for i, a := range r.Actions {
		field := fmt.Sprintf("actions.%d.", i)
		switch a.Kind {
		case "push", "mqtt":
		case "email":
			if len(a.To) == 0 {
				return invalid(field+"to", "name one address or more")
			}
			for _, to := range a.To {
				if !strings.Contains(to, "@") || strings.ContainsAny(to, "\r\n<>, ") {
					return invalid(field+"to", "this is not an email address")
				}
			}
		case "webhook":
			if u, err := url.Parse(a.URL); err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
				return invalid(field+"url", "use an address that starts with https:// or http://")
			}
			if a.Method == "" {
				r.Actions[i].Method = "POST"
			} else if a.Method != "GET" && a.Method != "POST" {
				return invalid(field+"method", "use GET or POST")
			}
		case "ptz_preset":
			if a.CameraID == "" || a.PresetID == "" {
				return invalid(field+"preset_id", "name camera_id and preset_id")
			}
		default:
			return invalid(field+"kind", "use push, email, webhook, mqtt or ptz_preset")
		}
	}
	return r.Schedule.check("schedule")
}

// Fits says if an event is one for this rule. now has the time zone of the box.
func (r *AlertRule) Fits(e Event, profile string, now time.Time) bool {
	if !r.Enabled || r.CameraIDs != nil && !slices.Contains(r.CameraIDs, e.CameraID) || len(r.Labels) > 0 && !slices.Contains(r.Labels, e.Label) ||
		e.Score < r.MinScore && e.Score > 0 || r.ProfileIDs != nil && !slices.Contains(r.ProfileIDs, profile) || len(r.Schedule) > 0 && !r.Schedule.Has(now) {
		return false
	}
	if len(r.ZoneNames) == 0 {
		return true
	}
	return slices.ContainsFunc(e.Zones, func(z string) bool { return slices.Contains(r.ZoneNames, z) })
}
