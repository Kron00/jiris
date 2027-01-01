package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

// SetupDone is the stamp file that jiris-firstboot creates when initial box setup completes.
var SetupDone = "/var/lib/jiris/done"

// wakeLabels are the detected non-motion object labels that wake a local screen in "wake" mode.
var wakeLabels = []string{
	"person", "car", "truck", "bus", "bicycle", "motorcycle",
	"dog", "cat", "bird", "horse", "sheep", "cow", "bear", "package",
}

func isWakeLabel(label string) bool { return slices.Contains(wakeLabels, label) }

// displayCamera is the minimal view-only camera summary exposed on display.sock.
// It intentionally excludes RTSP URLs, credentials, ONVIF URLs, masks, zones, and rules.
type displayCamera struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Online     bool   `json:"online"`
	SubWidth   int    `json:"sub_width"`
	SubHeight  int    `json:"sub_height"`
	MainWidth  int    `json:"main_width"`
	MainHeight int    `json:"main_height"`
}

type displayState struct {
	Mode       string          `json:"mode"`
	SetupReady bool            `json:"setup_ready"`
	Cameras    []displayCamera `json:"cameras"`
	LastWakeAt *time.Time      `json:"last_wake_at"`
}

type displayWake struct {
	CameraID string    `json:"camera_id"`
	Label    string    `json:"label"`
	At       time.Time `json:"at"`
}

func sameDisplayState(a, b displayState) bool {
	return a.Mode == b.Mode && a.SetupReady == b.SetupReady && slices.Equal(a.Cameras, b.Cameras)
}

func (a *Server) setupReady() bool {
	if a.SetupReady != nil {
		return a.SetupReady()
	}
	_, err := os.Stat(SetupDone)
	return err == nil
}

func (a *Server) buildDisplayState(ctx context.Context) (displayState, error) {
	settings, err := a.Settings(ctx)
	if err != nil {
		return displayState{}, err
	}
	all, err := store.List[model.Camera](ctx, a.Store, store.Cameras)
	if err != nil {
		return displayState{}, err
	}
	cams := make([]displayCamera, 0, len(all))
	for _, c := range all {
		var online bool
		var mainW, mainH, subW, subH int
		if a.Cameras != nil {
			st := a.Cameras.Status(c.ID)
			if st.State == "disabled" {
				continue
			}
			online = st.State == "online"
			mainW, mainH, subW, subH = a.Cameras.Dimensions(c.ID)
		} else if !c.Enabled {
			continue
		}
		cams = append(cams, displayCamera{
			ID:         c.ID,
			Name:       c.Name,
			Online:     online,
			SubWidth:   subW,
			SubHeight:  subH,
			MainWidth:  mainW,
			MainHeight: mainH,
		})
	}
	var lastWake *time.Time
	events, err := a.Store.Events(ctx, store.EventFilter{Labels: wakeLabels, Limit: 1})
	if err != nil {
		return displayState{}, err
	}
	if len(events) > 0 {
		at := events[0].StartedAt.UTC()
		lastWake = &at
	}
	return displayState{
		Mode:       settings.Display.Mode,
		SetupReady: a.setupReady(),
		Cameras:    cams,
		LastWakeAt: lastWake,
	}, nil
}

func exactPath(r *http.Request, want string) bool {
	return r.URL.Path == want && (r.URL.RawPath == "" || r.URL.RawPath == want)
}

func matchDisplayLiveStream(r *http.Request) (string, bool) {
	if r.URL.RawPath != "" && strings.Contains(strings.ToLower(r.URL.RawPath), "%2f") {
		return "", false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/cameras/")
	if !ok {
		return "", false
	}
	id, ok := strings.CutSuffix(rest, "/live/stream")
	if !ok || id == "" || id == "." || id == ".." || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// displayHandler serves ONLY the three read-only GET endpoints allowed on /run/jiris-display/display.sock.
// Every other path and every non-GET method is strictly refused with 403.
func (a *Server) displayHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !fromDisplay(r) {
			writeError(w, r, fail(http.StatusForbidden, "forbidden", "this endpoint is only for the local display"))
			return
		}
		if r.Method != http.MethodGet {
			writeError(w, r, fail(http.StatusForbidden, "forbidden", "the local display socket is read-only"))
			return
		}
		w = &unshared{ResponseWriter: w}
		var err error
		switch {
		case exactPath(r, "/api/v1/display/state"):
			err = a.getDisplayState(w, r)
		case exactPath(r, "/api/v1/display/events"):
			err = a.openDisplayEvents(w, r)
		default:
			if id, ok := matchDisplayLiveStream(r); ok {
				err = a.displayStreamLive(w, r, id)
			} else {
				err = fail(http.StatusForbidden, "forbidden", "this route is not available on the local display socket")
			}
		}
		if err != nil {
			writeError(w, r, err)
		}
	})
}

func (a *Server) getDisplayState(w http.ResponseWriter, r *http.Request) error {
	state, err := a.buildDisplayState(r.Context())
	if err != nil {
		return err
	}
	return reply(w, http.StatusOK, state)
}

func (a *Server) displayStreamLive(w http.ResponseWriter, r *http.Request, id string) error {
	return a.serveLiveStream(w, r, id, "display", func() bool { return true })
}

func (a *Server) openDisplayEvents(w http.ResponseWriter, r *http.Request) error {
	messages, leave := a.Events.join()
	defer leave()
	lastSent, err := a.buildDisplayState(r.Context())
	if err != nil {
		return err
	}
	out := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, ": hello\n\n")
	out.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if err := out.Flush(); err != nil {
		return nil
	}
	beatEvery := a.Events.Beat
	if beatEvery <= 0 {
		beatEvery = 20 * time.Second
	}
	beat := time.NewTicker(beatEvery)
	defer beat.Stop()

	var readyTicker *time.Ticker
	var readyCh <-chan time.Time
	if !lastSent.SetupReady {
		readyTicker = time.NewTicker(min(beatEvery, time.Second))
		defer readyTicker.Stop()
		readyCh = readyTicker.C
	}

	sendState := func() (sent bool, ok bool) {
		next, err := a.buildDisplayState(r.Context())
		if err != nil {
			return false, r.Context().Err() == nil
		}
		if sameDisplayState(lastSent, next) {
			return false, true
		}
		data, err := json.Marshal(next)
		if err != nil {
			return false, true
		}
		lastSent = next
		if lastSent.SetupReady && readyTicker != nil {
			readyTicker.Stop()
			readyCh = nil
		}
		fmt.Fprintf(w, "event: state\ndata: %s\n\n", data)
		out.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return true, out.Flush() == nil
	}

	for {
		select {
		case <-r.Context().Done():
			return nil
		case m, ok := <-messages:
			if !ok {
				return nil
			}
			switch m.name {
			case "event.started":
				var ev struct {
					CameraID  string    `json:"camera_id"`
					Label     string    `json:"label"`
					StartedAt time.Time `json:"started_at"`
				}
				if json.Unmarshal(m.data, &ev) != nil || !isWakeLabel(ev.Label) {
					continue
				}
				at := ev.StartedAt.UTC()
				if at.IsZero() {
					at = a.now().UTC()
				}
				data, err := json.Marshal(displayWake{CameraID: ev.CameraID, Label: ev.Label, At: at})
				if err != nil {
					continue
				}
				fmt.Fprintf(w, "event: wake\ndata: %s\n\n", data)
				out.SetWriteDeadline(time.Now().Add(30 * time.Second))
				if err := out.Flush(); err != nil {
					return nil
				}
			case "settings.changed", "camera.status", "display.sub":
				if _, ok := sendState(); !ok {
					return nil
				}
			}
		case <-readyCh:
			if a.setupReady() != lastSent.SetupReady {
				if _, ok := sendState(); !ok {
					return nil
				}
			}
		case <-beat.C:
			if a.setupReady() != lastSent.SetupReady {
				if _, ok := sendState(); !ok {
					return nil
				}
			}
			fmt.Fprint(w, ": keepalive\n\n")
			out.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if err := out.Flush(); err != nil {
				return nil
			}
		}
	}
}
