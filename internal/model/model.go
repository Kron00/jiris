// Package model has the objects of api/openapi.yaml that the store keeps.
package model

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// Invalid says which field of a request is wrong. Code is for the apps.
type Invalid struct{ Code, Field, Message string }

func (e *Invalid) Error() string { return e.Message }

func invalid(field, format string, args ...any) error {
	return &Invalid{"invalid", field, fmt.Sprintf(format, args...)}
}

type Stream struct {
	URL       string `json:"url"`
	Transport string `json:"transport,omitempty"`
	// BasicLogin lets JIris send the password in readable form, to a camera that takes nothing else.
	BasicLogin bool `json:"basic_login,omitempty"`
}

type RecordSettings struct {
	Mode        string `json:"mode"`
	PreSeconds  int    `json:"pre_seconds"`
	PostSeconds int    `json:"post_seconds"`
	KeepDays    *int   `json:"keep_days"`
	MaxGB       *int   `json:"max_gb"`
}

type Point [2]float64

type MotionSettings struct {
	Enabled     bool      `json:"enabled"`
	Sensitivity int       `json:"sensitivity"`
	Masks       [][]Point `json:"masks"`
}

type DetectSettings struct {
	Enabled  bool     `json:"enabled"`
	Labels   []string `json:"labels"`
	MinScore float64  `json:"min_score"`
	FPS      float64  `json:"fps"`
}

type Zone struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Area       []Point  `json:"area"`
	Labels     []string `json:"labels"`
	MinSeconds float64  `json:"min_seconds"`
}

// Camera is what the store keeps. The API never sends Password.
type Camera struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Enabled  bool           `json:"enabled"`
	Username string         `json:"username"`
	Password string         `json:"password,omitempty"`
	OnvifURL *string        `json:"onvif_url"`
	Main     Stream         `json:"main"`
	Sub      *Stream        `json:"sub"`
	Audio    bool           `json:"audio"`
	Record   RecordSettings `json:"record"`
	Motion   MotionSettings `json:"motion"`
	Detect   DetectSettings `json:"detect"`
	Zones    []Zone         `json:"zones"`
}

// NewCamera has the defaults of the contract.
func NewCamera(id string) Camera {
	return Camera{
		ID: id, Enabled: true, Audio: true,
		Record: RecordSettings{Mode: "continuous", PreSeconds: 5, PostSeconds: 10},
		Motion: MotionSettings{Enabled: true, Sensitivity: 50, Masks: [][]Point{}},
		Detect: DetectSettings{Enabled: true, Labels: []string{"person", "car", "dog", "cat"}, MinScore: 0.6, FPS: 5},
		Zones:  []Zone{},
	}
}

func checkStream(field string, s *Stream) error {
	u, err := url.Parse(s.URL)
	if err != nil || u.Host == "" || u.Scheme != "rtsp" && u.Scheme != "rtsps" {
		return invalid(field+".url", "this is not an RTSP address")
	}
	if u.User != nil {
		return invalid(field+".url", "put the login into username and password, not into the address")
	}
	if s.Transport == "" {
		s.Transport = "tcp"
	}
	if s.Transport != "tcp" && s.Transport != "udp" {
		return invalid(field+".transport", "use tcp or udp")
	}
	return nil
}

func checkArea(field string, area []Point) error {
	if len(area) < 3 {
		return invalid(field, "an area needs three points or more")
	}
	for _, p := range area {
		if p[0] < 0 || p[0] > 1 || p[1] < 0 || p[1] > 1 {
			return invalid(field, "points are between 0 and 1")
		}
	}
	return nil
}

func between[T int | float64](field string, v, low, high T) error {
	if v < low || v > high {
		return invalid(field, "use a number from %v to %v", low, high)
	}
	return nil
}

// Check refuses a camera that cannot work, and fills in what is missing.
func (c *Camera) Check(newID func() string) error {
	c.Name = strings.TrimSpace(c.Name)
	if n := utf8.RuneCountInString(c.Name); n < 1 || n > 60 {
		return invalid("name", "a name has 1 to 60 characters")
	}
	errs := []error{checkStream("main", &c.Main)}
	if c.Sub != nil {
		errs = append(errs, checkStream("sub", c.Sub))
	}
	switch c.Record.Mode {
	case "continuous", "events", "off":
	default:
		errs = append(errs, invalid("record.mode", "use continuous, events or off"))
	}
	errs = append(errs,
		between("record.pre_seconds", c.Record.PreSeconds, 0, 60),
		between("record.post_seconds", c.Record.PostSeconds, 0, 300),
		between("motion.sensitivity", c.Motion.Sensitivity, 1, 100),
		between("detect.min_score", c.Detect.MinScore, 0.1, 0.99),
		between("detect.fps", c.Detect.FPS, 0.1, 15))
	if c.Record.KeepDays != nil {
		errs = append(errs, between("record.keep_days", *c.Record.KeepDays, 1, 3650))
	}
	if c.Record.MaxGB != nil {
		errs = append(errs, between("record.max_gb", *c.Record.MaxGB, 1, 1_000_000))
	}
	for i, mask := range c.Motion.Masks {
		errs = append(errs, checkArea(fmt.Sprintf("motion.masks.%d", i), mask))
	}
	for i := range c.Zones {
		z := &c.Zones[i]
		if z.ID == "" {
			z.ID = newID()
		}
		if strings.TrimSpace(z.Name) == "" {
			errs = append(errs, invalid(fmt.Sprintf("zones.%d.name", i), "a zone needs a name"))
		}
		errs = append(errs, checkArea(fmt.Sprintf("zones.%d.area", i), z.Area))
	}
	for _, err := range errs { // the first one is enough for a person
		if err != nil {
			return err
		}
	}
	return nil
}

// Roles, from the least to the most.
var Roles = map[string]int{"viewer": 1, "operator": 2, "admin": 3}

// User is a person. PasswordHash is empty until they set a password.
type User struct {
	ID           string   `json:"id"`
	Username     string   `json:"username"`
	Role         string   `json:"role"`
	CameraIDs    []string `json:"camera_ids"` // nil: all
	PasswordHash string   `json:"password_hash,omitempty"`
}

func (u *User) Check() error {
	u.Username = strings.TrimSpace(u.Username)
	if n := utf8.RuneCountInString(u.Username); n < 1 || n > 60 {
		return invalid("username", "a name has 1 to 60 characters")
	}
	if Roles[u.Role] == 0 {
		return invalid("role", "use viewer, operator or admin")
	}
	return nil
}

// Status is how a camera works right now.
type Status struct {
	State     string    `json:"state"`
	Recording bool      `json:"recording"`
	Problem   *string   `json:"problem"`
	Since     time.Time `json:"since"`
	Codec     string    `json:"codec,omitempty"`
	Width     int       `json:"width,omitempty"`
	Height    int       `json:"height,omitempty"`
	FPS       float64   `json:"fps,omitempty"`
	Kbps      int       `json:"kbps,omitempty"`
}

var ErrForbidden = errors.New("not allowed")

// Event is something that a camera saw.
type Event struct {
	ID           string     `json:"id"`
	CameraID     string     `json:"camera_id"`
	Label        string     `json:"label"`
	Score        float64    `json:"score"`
	Zones        []string   `json:"zones"`
	Box          []float64  `json:"box,omitempty"`
	StartedAt    time.Time  `json:"started_at"`
	EndedAt      *time.Time `json:"ended_at"`
	HasRecording bool       `json:"has_recording"`
	Starred      bool       `json:"starred"`
	Reviewed     bool       `json:"reviewed"`
	Note         string     `json:"note"`
}

// Export is an MP4 file that somebody made from a recording.
type Export struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CameraID  string    `json:"camera_id"`
	UserID    string    `json:"user_id"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Timelapse int       `json:"timelapse"`
	State     string    `json:"state"`
	Progress  float64   `json:"progress"`
	Bytes     int64     `json:"bytes"`
	Problem   *string   `json:"problem"`
	CreatedAt time.Time `json:"created_at"`
}
