package model

import (
	"encoding/pem"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // checks names of time zones also on a PC without the list
)

type StorageSettings struct {
	KeepFreePercent int  `json:"keep_free_percent"`
	DefaultKeepDays *int `json:"default_keep_days"`
	// Archive is where recordings go when they are not new any more. nil: they stay here.
	Archive *ArchiveSettings `json:"archive"`
}

// ArchiveSettings are for a folder on a NAS.
type ArchiveSettings struct {
	URL        string `json:"url"`
	Username   string `json:"username"`
	Password   string `json:"password,omitempty"`
	AfterHours int    `json:"after_hours"`
	MaxGB      *int   `json:"max_gb"`
}

func (a *ArchiveSettings) check() error {
	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme != "smb" || u.Hostname() == "" || strings.Trim(u.Path, "/") == "" || u.RawQuery != "" || u.Fragment != "" {
		return invalid("storage.archive.url", "use an address such as smb://nas.example/share/folder")
	}
	if u.User != nil {
		return invalid("storage.archive.url", "put the login into username and password, not into the address")
	}
	if slices.Contains(strings.Split(u.Path, "/"), "..") {
		return invalid("storage.archive.url", "a folder cannot be ..")
	}
	if a.AfterHours == 0 {
		a.AfterHours = 24
	}
	if err := between("storage.archive.after_hours", a.AfterHours, 1, 24*365); err != nil {
		return err
	}
	if a.MaxGB != nil {
		return between("storage.archive.max_gb", *a.MaxGB, 1, 1_000_000)
	}
	return nil
}

type UpdateSettings struct {
	Mode     string `json:"mode"`
	FromHour int    `json:"from_hour"`
	ToHour   int    `json:"to_hour"`
	// Restart says if the PC restarts by itself, in the same hours, when an update of Ubuntu needs that.
	Restart string `json:"restart"`
}

type EmailSettings struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
	From     string `json:"from"`
}

type MQTTSettings struct {
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
	Prefix   string `json:"prefix"`
}

// PushSettings are the key for Apple's push notifications.
type PushSettings struct {
	KeyID  string `json:"key_id"`
	TeamID string `json:"team_id"`
	Topic  string `json:"topic"` // the bundle ID of the app
	Key    string `json:"key,omitempty"`
}

// RemoteSettings make the API reachable for phones that are not at home, through a Cloudflare Tunnel.
type RemoteSettings struct {
	Enabled bool `json:"enabled"`
	// Address is the public name, such as jiris.example.com.
	Address     string `json:"address"`
	TunnelToken string `json:"tunnel_token,omitempty"`
	// Stun lets phones that are away get WebRTC video directly. Empty: they use HLS through the tunnel.
	Stun string `json:"stun"`
}

// Settings of the box. The API never sends the passwords and the token.
type Settings struct {
	Name     string          `json:"name"`
	Timezone string          `json:"timezone"`
	Storage  StorageSettings `json:"storage"`
	Updates  UpdateSettings  `json:"updates"`
	Remote   RemoteSettings  `json:"remote"`
	Push     *PushSettings   `json:"push"`
	Email    *EmailSettings  `json:"email"`
	MQTT     *MQTTSettings   `json:"mqtt"`
}

func NewSettings(name string) Settings {
	return Settings{Name: name, Timezone: "UTC", Storage: StorageSettings{KeepFreePercent: 5},
		Updates: UpdateSettings{Mode: "automatic", FromHour: 3, ToHour: 5, Restart: "off"}, Remote: RemoteSettings{Stun: "stun:stun.cloudflare.com:3478"}}
}

var hostname = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
var appleID = regexp.MustCompile(`^[A-Z0-9]{10}$`)
var tunnelToken = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{40,1000}$`)

func (s *Settings) Check() error {
	s.Name = strings.TrimSpace(s.Name)
	if n := len([]rune(s.Name)); n < 1 || n > 60 {
		return invalid("name", "a name has 1 to 60 characters")
	}
	if _, err := time.LoadLocation(s.Timezone); err != nil || s.Timezone == "" || s.Timezone == "Local" {
		return invalid("timezone", "use a name such as America/Chicago")
	}
	if err := between("storage.keep_free_percent", s.Storage.KeepFreePercent, 1, 50); err != nil {
		return err
	}
	if a := s.Storage.Archive; a != nil {
		if err := a.check(); err != nil {
			return err
		}
	}
	if d := s.Storage.DefaultKeepDays; d != nil {
		if err := between("storage.default_keep_days", *d, 1, 3650); err != nil {
			return err
		}
	}
	if m := s.Updates.Mode; m != "automatic" && m != "notify" && m != "off" {
		return invalid("updates.mode", "use automatic, notify or off")
	}
	if r := s.Updates.Restart; r != "automatic" && r != "off" {
		return invalid("updates.restart", "use automatic or off")
	}
	for field, hour := range map[string]int{"updates.from_hour": s.Updates.FromHour, "updates.to_hour": s.Updates.ToHour} {
		if err := between(field, hour, 0, 23); err != nil {
			return err
		}
	}
	r := &s.Remote
	r.Address = strings.ToLower(strings.TrimSpace(r.Address))
	if r.Address != "" && !hostname.MatchString(r.Address) {
		return invalid("remote.address", "use a name such as jiris.example.com, without https://")
	}
	if r.TunnelToken != "" && !tunnelToken.MatchString(r.TunnelToken) {
		return invalid("remote.tunnel_token", "this is not a token of a Cloudflare tunnel")
	}
	if r.Enabled && (r.Address == "" || r.TunnelToken == "") {
		return invalid("remote.enabled", "set address and tunnel_token first")
	}
	if r.Stun != "" && !strings.HasPrefix(r.Stun, "stun:") {
		return invalid("remote.stun", "use an address such as stun:stun.cloudflare.com:3478, or nothing")
	}
	if p := s.Push; p != nil {
		if !appleID.MatchString(p.KeyID) || !appleID.MatchString(p.TeamID) || p.Topic == "" {
			return invalid("push.key_id", "push needs key_id, team_id (10 letters and digits each), topic and key")
		}
		if block, _ := pem.Decode([]byte(p.Key)); block == nil {
			return invalid("push.key", "use the whole content of the .p8 file")
		}
	}
	if e := s.Email; e != nil {
		if e.Host == "" || e.From == "" {
			return invalid("email.host", "email needs host and from")
		}
		if e.Port == 0 {
			e.Port = 587
		}
		if err := between("email.port", e.Port, 1, 65535); err != nil {
			return err
		}
	}
	if m := s.MQTT; m != nil {
		if u, err := url.Parse(m.URL); err != nil || u.Host == "" || !strings.Contains("mqtt mqtts tcp ssl ws wss", u.Scheme) {
			return invalid("mqtt.url", "use an address such as mqtt://192.0.2.10:1883")
		}
		if m.Prefix == "" {
			m.Prefix = "jiris"
		}
	}
	return nil
}

// DetectionSettings say which detector the box uses.
type DetectionSettings struct {
	// Order of the kinds of detectors, best first. The first one that works is used.
	Order []string `json:"order"`
	Model string   `json:"model"`
}

var detectorKinds = []string{"coral_pcie", "coral_usb", "nvidia", "openvino_gpu", "openvino_npu", "cpu"}

func NewDetectionSettings() DetectionSettings {
	return DetectionSettings{Order: slices.Clone(detectorKinds)}
}

func (d *DetectionSettings) Check() error {
	if len(d.Order) == 0 {
		return invalid("order", "name one kind or more")
	}
	for i, kind := range d.Order {
		if !slices.Contains(detectorKinds, kind) || slices.Contains(d.Order[:i], kind) {
			return invalid("order", "use each of coral_pcie, coral_usb, nvidia, openvino_gpu, openvino_npu and cpu once or not at all")
		}
	}
	if len(d.Model) > 100 || strings.ContainsAny(d.Model, "/\\\x00") {
		return invalid("model", "use the name of a model, or nothing")
	}
	return nil
}
