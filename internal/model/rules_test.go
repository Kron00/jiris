package model

import (
	"encoding/json"
	"testing"
	"time"
)

func TestPatchReplacesLists(t *testing.T) {
	c := NewCamera("a")
	c.Zones = []Zone{{ID: "1", Name: "Drive", Labels: []string{"car"}}, {ID: "2", Name: "Door"}}
	c.Password = "secret"
	if err := Patch(&c, []byte(`{"zones":[{"name":"Path"}],"record":{"mode":"events"},"sub":null}`)); err != nil {
		t.Fatal(err)
	}
	if len(c.Zones) != 1 || c.Zones[0].Name != "Path" || c.Zones[0].Labels != nil || c.Zones[0].ID != "" {
		t.Errorf("the old zone is still in there: %+v", c.Zones)
	}
	if c.Record.Mode != "events" || c.Record.PreSeconds != 5 || c.Password != "secret" || !c.Enabled {
		t.Errorf("%+v", c)
	}
	for _, wrong := range []string{`{"nmae":"x"}`, `[]`, `null`, `{"record":{"mod":"off"}}`, `{`} {
		if err := Patch(&c, []byte(wrong)); err == nil {
			t.Errorf("%s was accepted", wrong)
		}
	}
}

func TestSchedule(t *testing.T) {
	night := Schedule{{Days: []string{"mon"}, From: "22:00", To: "06:00"}, {Days: []string{"sat"}, From: "09:00", To: "17:00"}}
	for text, want := range map[string]bool{ // 2027-01-04 is a Monday
		"2027-01-04T21:59:59Z": false, "2027-01-04T22:00:00Z": true, "2027-01-05T05:59:00Z": true, "2027-01-05T06:00:00Z": false,
		"2027-01-05T22:30:00Z": false, "2027-01-09T09:00:00Z": true, "2027-01-09T17:00:00Z": false, "2027-01-04T03:00:00Z": false,
	} {
		at, _ := time.Parse(time.RFC3339, text)
		if night.Has(at) != want {
			t.Errorf("%s: want %v", text, want)
		}
	}
}

func TestActiveProfile(t *testing.T) {
	profiles := []Profile{{ID: "home"}, {ID: "night", Schedule: Schedule{{Days: days, From: "22:00", To: "06:00"}}}}
	day, _ := time.Parse(time.RFC3339, "2027-01-04T12:00:00Z")
	night := day.Add(11 * time.Hour)
	later := night.Add(-time.Hour)
	for name, c := range map[string]struct {
		hand ActiveProfile
		now  time.Time
		want string
	}{
		"by day nothing":                    {ActiveProfile{}, day, ""},
		"the schedule at night":             {ActiveProfile{}, night, "night"},
		"by hand":                           {ActiveProfile{ID: "home"}, day, "home"},
		"by hand until the schedule speaks": {ActiveProfile{ID: "home"}, night, "night"},
		"by hand at night":                  {ActiveProfile{ID: "home", Scheduled: "night"}, night, "home"},
		"until, before":                     {ActiveProfile{ID: "home", Until: &night}, later, "home"},
		"until, after":                      {ActiveProfile{ID: "home", Until: &later}, night, "night"},
		"deleted":                           {ActiveProfile{ID: "gone"}, day, ""},
	} {
		if got, _ := c.hand.Active(profiles, c.now); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestRules(t *testing.T) {
	now := time.Now()
	event := Event{CameraID: "door", Label: "person", Score: 0.8, Zones: []string{"Path"}}
	for text, want := range map[string]bool{
		`{}`: true, `{"enabled":false}`: false, `{"camera_ids":["door"]}`: true, `{"camera_ids":[]}`: false, `{"labels":["car"]}`: false,
		`{"labels":["car","person"]}`: true, `{"zone_names":["Path"]}`: true, `{"zone_names":["Street"]}`: false, `{"min_score":0.9}`: false,
		`{"profile_ids":["away"]}`: true, `{"profile_ids":["home"]}`: false,
	} {
		rule := NewAlertRule("1")
		if err := Patch(&rule, []byte(text)); err != nil {
			t.Fatal(err)
		}
		if rule.Fits(event, "away", now) != want {
			t.Errorf("%s: want %v", text, want)
		}
	}
	p := Profile{Name: "Night", CameraOverrides: map[string]json.RawMessage{"door": json.RawMessage(`{"record":{"mode":"events"}}`)}}
	if err := p.Check(); err != nil {
		t.Error(err)
	}
	for _, wrong := range []string{`{"password":"x"}`, `{"main":{"url":"rtsp://192.0.2.1/"}}`, `{"record":{"mode":"no"}}`, `{"x":1}`} {
		p.CameraOverrides["door"] = json.RawMessage(wrong)
		if err := p.Check(); err == nil {
			t.Errorf("%s was accepted", wrong)
		}
	}
}
