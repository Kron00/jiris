package model

import (
	"encoding/pem"
	"math"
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

// DisplaySettings control the local camera wall on a monitor plugged into the box.
type DisplaySettings struct {
	Mode string `json:"mode"`
}

// HomeSettings say where the house is, for quiet notifications when somebody is home.
type HomeSettings struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
	RadiusM   int      `json:"radius_m"`
}

func (h *HomeSettings) check() error {
	if h.Latitude == nil || math.IsNaN(*h.Latitude) || math.IsInf(*h.Latitude, 0) {
		return invalid("home.latitude", "use a latitude from -90 to 90")
	}
	if err := between("home.latitude", *h.Latitude, -90, 90); err != nil {
		return err
	}
	if h.Longitude == nil || math.IsNaN(*h.Longitude) || math.IsInf(*h.Longitude, 0) {
		return invalid("home.longitude", "use a longitude from -180 to 180")
	}
	if err := between("home.longitude", *h.Longitude, -180, 180); err != nil {
		return err
	}
	if h.RadiusM == 0 {
		h.RadiusM = 200
	}
	return between("home.radius_m", h.RadiusM, 100, 1000)
}

// NightWindow is the local-time range when alerts always buzz, even if somebody is home.
// When To is earlier than From, it wraps across midnight.
type NightWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func parseClock(text string) (int, error) {
	if len(text) != 5 || text[2] != ':' {
		return 0, invalid("", "use a time such as 23:00")
	}
	t, err := time.Parse("15:04", text)
	if err != nil {
		return 0, err
	}
	return t.Hour()*60 + t.Minute(), nil
}

func (n *NightWindow) Check() error {
	from, err := parseClock(n.From)
	if err != nil {
		return invalid("night.from", "use a time such as 23:00")
	}
	to, err := parseClock(n.To)
	if err != nil {
		return invalid("night.to", "use a time such as 06:00")
	}
	if from == to {
		return invalid("night.to", "from and to must be different")
	}
	return nil
}

// Has says whether now (in the box's local timezone) falls inside [From, To).
// Comparing local wall-clock minutes handles overnight wrap and DST transitions cleanly.
func (n *NightWindow) Has(now time.Time) bool {
	if n == nil {
		return false
	}
	from, err1 := parseClock(n.From)
	to, err2 := parseClock(n.To)
	if err1 != nil || err2 != nil || from == to {
		return false
	}
	at := now.Hour()*60 + now.Minute()
	if from < to {
		return at >= from && at < to
	}
	return at >= from || at < to
}

// NotificationPrefs are one user's notification preferences.
type NotificationPrefs struct {
	QuietWhenHome bool         `json:"quiet_when_home"`
	Night         *NightWindow `json:"night"`
}

func NewNotificationPrefs() NotificationPrefs {
	return NotificationPrefs{
		QuietWhenHome: false,
		Night:         &NightWindow{From: "23:00", To: "06:00"},
	}
}

func (p *NotificationPrefs) Check() error {
	if p.Night != nil {
		return p.Night.Check()
	}
	return nil
}

// Settings of the box. The API never sends the passwords and the token.
type Settings struct {
	Name     string          `json:"name"`
	Timezone string          `json:"timezone"`
	Home     *HomeSettings   `json:"home"`
	Storage  StorageSettings `json:"storage"`
	Updates  UpdateSettings  `json:"updates"`
	Remote   RemoteSettings  `json:"remote"`
	Display  DisplaySettings `json:"display"`
	Push     *PushSettings   `json:"push"`
	Email    *EmailSettings  `json:"email"`
	MQTT     *MQTTSettings   `json:"mqtt"`
}

func NewSettings(name string) Settings {
	return Settings{Name: name, Timezone: "UTC", Storage: StorageSettings{KeepFreePercent: 5},
		Updates: UpdateSettings{Mode: "automatic", FromHour: 3, ToHour: 5, Restart: "off"},
		Remote:  RemoteSettings{Stun: "stun:stun.cloudflare.com:3478"},
		Display: DisplaySettings{Mode: "off"}}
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
	if h := s.Home; h != nil {
		if err := h.check(); err != nil {
			return err
		}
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
	if s.Display.Mode == "" {
		s.Display.Mode = "off"
	}
	if m := s.Display.Mode; m != "off" && m != "wake" && m != "always" {
		return invalid("display.mode", "use off, wake or always")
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
