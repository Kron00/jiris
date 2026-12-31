package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/safefile"
	"github.com/Kron00/jiris/internal/store"
)

// --- detection

const detectionID = "detection"

// Detection is which accelerator and model the owner prefers.
func (a *Server) Detection(ctx context.Context) (model.DetectionSettings, error) {
	d := model.NewDetectionSettings()
	err := a.Store.Get(ctx, store.Settings, detectionID, &d)
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return d, err
}

func (a *Server) getDetection(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	d, err := a.Detection(r.Context())
	if err != nil {
		return err
	}
	return reply(w, 200, d)
}

func (a *Server) updateDetection(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var saved model.DetectionSettings
	err := a.Store.Edit(r.Context(), s.Actor(), "updateDetectionSettings", store.Settings, detectionID, func(now json.RawMessage) (any, error) {
		saved = model.NewDetectionSettings()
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
	if err := a.changed(r.Context(), store.Settings, detectionID); err != nil {
		return err
	}
	return reply(w, 200, saved)
}

func (a *Server) listDetectors(w http.ResponseWriter, _ *http.Request, _ *access.Session) error {
	type public struct {
		ID         string  `json:"id"`
		Kind       string  `json:"kind"`
		Name       string  `json:"name"`
		State      string  `json:"state"`
		Problem    *string `json:"problem"`
		Model      string  `json:"model,omitempty"`
		MSPerFrame float64 `json:"ms_per_frame"`
	}
	list := []public{}
	if a.Detector != nil {
		status := a.Detector.Status()
		for _, d := range status.Detectors {
			one := public{ID: d.ID, Kind: d.Kind, Name: d.Name, State: "ready", Problem: d.Problem, MSPerFrame: d.MS}
			switch {
			case d.ID == status.Active:
				one.State, one.Model = "active", status.Model
			case d.State == "failed" || d.State == "missing_driver":
				one.State = "failed"
				if d.Problem == nil {
					one.Problem = &d.State
				}
			}
			list = append(list, one)
		}
	}
	return reply(w, 200, list)
}

// --- system

// usage remembers the numbers of the kernel, because a share of the CPU needs two of them.
type usage struct {
	mutex      sync.Mutex
	busy, all  float64
	percent    float64
	at         time.Time
	tailscale  any
	tailscaled time.Time
}

func (u *usage) cpu() float64 {
	u.mutex.Lock()
	defer u.mutex.Unlock()
	if time.Since(u.at) < time.Second {
		return u.percent
	}
	text, err := os.ReadFile("/proc/stat")
	line, _, _ := strings.Cut(string(text), "\n")
	fields := strings.Fields(line)
	if err != nil || len(fields) < 6 {
		return 0
	}
	var all, idle float64
	for i, field := range fields[1:min(len(fields), 9)] {
		n, _ := strconv.ParseFloat(field, 64)
		all += n
		if i == 3 || i == 4 {
			idle += n
		}
	}
	if all > u.all {
		u.percent = round(100 * (1 - (idle-(u.all-u.busy))/(all-u.all)))
	}
	u.all, u.busy, u.at = all, all-idle, time.Now()
	return u.percent
}

func round(v float64) float64 { return float64(int(v*10+0.5)) / 10 }

func memory() float64 {
	text, _ := os.ReadFile("/proc/meminfo")
	values := map[string]float64{}
	for line := range strings.Lines(string(text)) {
		if fields := strings.Fields(line); len(fields) >= 2 {
			values[fields[0]], _ = strconv.ParseFloat(fields[1], 64)
		}
	}
	if values["MemTotal:"] == 0 {
		return 0
	}
	return round(100 * (1 - values["MemAvailable:"]/values["MemTotal:"]))
}

// temperature is the hottest sensor of the CPU, or nil.
func temperature() *float64 {
	var hottest *float64
	files, _ := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	for _, file := range files {
		text, err := os.ReadFile(file)
		milli, err2 := strconv.ParseFloat(strings.TrimSpace(string(text)), 64)
		if v := milli / 1000; err == nil && err2 == nil && v > 0 && v < 150 && (hottest == nil || v > *hottest) {
			hottest = &v
		}
	}
	return hottest
}

func (u *usage) tailnet(ctx context.Context) any {
	u.mutex.Lock()
	defer u.mutex.Unlock()
	if time.Since(u.tailscaled) < 30*time.Second {
		return u.tailscale
	}
	type state struct {
		State string `json:"state"`
		Name  string `json:"name"`
	}
	now := state{State: "off"}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if text, err := exec.CommandContext(ctx, "tailscale", "status", "--json", "--peers=false").Output(); err == nil {
		var s struct {
			BackendState string
			Self         struct {
				DNSName string
				Online  bool
			}
		}
		if json.Unmarshal(text, &s) == nil {
			now = state{State: "disconnected", Name: strings.TrimSuffix(s.Self.DNSName, ".")}
			if s.BackendState == "Running" && s.Self.Online {
				now.State = "connected"
			}
		}
	}
	u.tailscale, u.tailscaled = now, time.Now()
	return now
}

// RestartNeeded is the file that packages of Ubuntu make when they need a restart. It goes away with the restart.
var RestartNeeded = "/run/reboot-required"

func restartNeeded() *time.Time {
	since, err := born(RestartNeeded)
	if err != nil {
		return nil
	}
	since = since.UTC()
	return &since
}

type disk struct {
	Path    string  `json:"path"`
	TotalGB float64 `json:"total_gb"`
	UsedGB  float64 `json:"used_gb"`
}

func space(path string) (disk, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return disk{}, err
	}
	size := float64(fs.Bsize) / 1e9
	return disk{path, round(float64(fs.Blocks) * size), round(float64(fs.Blocks-fs.Bavail) * size)}, nil
}

// Problem is something that the owner should know now.
type Problem struct {
	Code     string    `json:"code"`
	CameraID string    `json:"camera_id,omitempty"`
	Since    time.Time `json:"since"`
	Detail   string    `json:"detail,omitempty"` // for the owner's agent, not translated
}

// Problems lists what does not work.
func (a *Server) Problems(ctx context.Context) ([]Problem, error) {
	list := []Problem{}
	if err := a.Cameras.Healthy(); err != nil {
		list = append(list, Problem{Code: "disk", Since: a.started})
	}
	if a.Cameras.Archive != nil {
		if err, since := a.Cameras.Archive.Problem(); err != nil {
			list = append(list, Problem{Code: "archive", Since: since.UTC(), Detail: err.Error()})
		}
	}
	all, err := store.List[model.Camera](ctx, a.Store, store.Cameras)
	if err != nil {
		return nil, err
	}
	detects := false
	for _, c := range all {
		if s := a.Cameras.Status(c.ID); s.State == "offline" {
			list = append(list, Problem{Code: "camera_offline", CameraID: c.ID, Since: s.Since})
		}
		detects = detects || c.Enabled && c.Detect.Enabled
	}
	if detects && (a.Detector == nil || a.Detector.Status().Active == "") {
		list = append(list, Problem{Code: "no_detector", Since: a.started})
	}
	return list, nil
}

func (a *Server) getSystem(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	settings, err := a.Settings(r.Context())
	if err != nil {
		return err
	}
	problems, err := a.Problems(r.Context())
	if err != nil {
		return err
	}
	disks := []disk{}
	for _, path := range []string{a.Cameras.Folder, a.Data} {
		if one, err := space(path); err == nil && !slices.ContainsFunc(disks, func(d disk) bool { return d.TotalGB == one.TotalGB && d.UsedGB == one.UsedGB }) {
			disks = append(disks, one)
		}
	}
	if settings.Storage.Archive != nil && a.Cameras.Archive != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		if total, used, err := a.Cameras.Archive.Space(ctx); err == nil {
			disks = append(disks, disk{"archive", round(float64(total) / 1e9), round(float64(used) / 1e9)})
		}
		cancel()
	}
	var days *float64
	if old, err := a.Store.Oldest(r.Context(), "", time.Time{}, 1); err == nil && len(old) > 0 {
		n := round(time.Since(old[0].Start).Hours() / 24)
		days = &n
	}
	var up float64
	if text, err := os.ReadFile("/proc/uptime"); err == nil {
		up, _ = strconv.ParseFloat(strings.Fields(string(text) + " 0")[0], 64)
	}
	return reply(w, 200, map[string]any{"name": settings.Name, "version": a.Version, "uptime_seconds": int(up), "cpu_percent": a.usage.cpu(), "memory_percent": memory(),
		"temperature": temperature(), "restart_needed_since": restartNeeded(), "disks": disks, "days_of_recording": days, "tailscale": a.usage.tailnet(r.Context()), "problems": problems})
}

// --- updates

// UpdateState is where jiris-update writes what it did.
var UpdateState = "/var/lib/jiris/update.json"

func (a *Server) getUpdate(w http.ResponseWriter, _ *http.Request, _ *access.Session) error {
	var s struct {
		Checked  float64           `json:"checked"`
		Newest   *string           `json:"newest"`
		Notes    string            `json:"notes"`
		Problem  *string           `json:"problem"`
		Previous *string           `json:"previous"`
		Pending  *struct{}         `json:"pending"`
		Bad      map[string]string `json:"bad"`
	}
	if text, err := os.ReadFile(UpdateState); err == nil {
		if err := json.Unmarshal(text, &s); err != nil {
			slog.Error("cannot read the state of the updater", "error", err)
		}
	}
	state := "idle"
	if s.Pending != nil {
		state = "installing"
	} else if s.Problem != nil {
		state = "failed"
	}
	if _, err := os.Stat(filepath.Join(a.Data, "update-request")); err == nil {
		state = "checking"
	}
	var checked *time.Time
	if s.Checked > 0 {
		at := time.Unix(int64(s.Checked), 0).UTC()
		checked = &at
	}
	if s.Bad == nil {
		s.Bad = map[string]string{}
	}
	return reply(w, 200, map[string]any{"version": a.Version, "newest": s.Newest, "notes": s.Notes, "state": state, "problem": s.Problem, "checked_at": checked,
		"can_roll_back": s.Previous != nil, "skipped": s.Bad})
}

func (a *Server) startUpdate(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in struct {
		Action string `json:"action"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	word := map[string]string{"check": "check", "install": "now", "rollback": "rollback"}[in.Action]
	if word == "" {
		return &model.Invalid{Code: "invalid", Field: "action", Message: "use check, install or rollback"}
	}
	path := filepath.Join(a.Data, "update-request")
	if err := safefile.Replace(path, []byte(word), 0o600); err != nil {
		return err
	}
	slog.Info("somebody asked the updater", "action", in.Action, "by", s.Name)
	w.WriteHeader(http.StatusAccepted)
	return nil
}
