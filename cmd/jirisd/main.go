// Command jirisd is the recorder: it reads the cameras, records them and answers the apps.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/agent"
	"github.com/Kron00/jiris/internal/alert"
	"github.com/Kron00/jiris/internal/api"
	"github.com/Kron00/jiris/internal/archive"
	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/detect"
	"github.com/Kron00/jiris/internal/display"
	"github.com/Kron00/jiris/internal/export"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/safefile"
	"github.com/Kron00/jiris/internal/store"
	"github.com/Kron00/jiris/internal/strip"
	"github.com/Kron00/jiris/internal/watch"
)

// version comes from bin/bundle.
var version = "0.0.0"

func env(name, other string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return other
}

func main() {
	switch filepath.Base(os.Args[0]) { // the same file with another name
	case "jiris":
		os.Exit(agent.Command(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	case "jiris-display":
		os.Exit(display.Command(context.Background(), os.Args[1:]))
	}
	if err := run(); err != nil {
		slog.Error("jirisd stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	data := env("JIRIS_DATA", "/srv/jiris/data")
	db, err := store.Open(filepath.Join(data, "jiris.db"))
	if err != nil {
		return err
	}
	defer db.Close()

	events, who := api.NewStream(), access.New(db)
	// The stick puts the first pairing code here.
	if code, err := os.ReadFile(env("JIRIS_PAIRING_CODE_FILE", filepath.Join(data, "pairing-code"))); err == nil {
		if err := who.First(ctx, strings.TrimSpace(string(code))); err != nil {
			return err
		}
	}
	manager := &cameras.Manager{
		Store:  db,
		Folder: env("JIRIS_RECORDINGS", "/srv/jiris/recordings"),
		Changed: func(id string, s model.Status) {
			events.Send("camera.status", id, map[string]any{"id": id, "status": s})
		},
		SubChanged: func(id string) {
			events.SendDisplay("display.sub", id)
		},
	}
	if err := manager.Start(ctx); err != nil {
		return err
	}
	name, _ := os.Hostname()
	certificate, fingerprint, err := api.Certificate(ctx, db)
	if err != nil {
		return err
	}
	secureAddress := env("JIRIS_LISTEN_TLS", ":8481")
	_, securePort, _ := net.SplitHostPort(secureAddress)
	var settingsCache settingsBox
	var alertsPtr atomic.Pointer[alert.Alerts]
	server := &api.Server{Version: version, Fingerprint: fingerprint, LocalPort: securePort, BoxName: name, Store: db, Access: who, Cameras: manager, Events: events, Data: data,
		Apply: func(s model.Settings) error {
			settingsCache.set(s)
			if a := alertsPtr.Load(); a != nil {
				a.Prewarm()
			}
			return handOver(data, s)
		}}
	manager.Archive = &archive.Archive{Settings: func(ctx context.Context) (*model.ArchiveSettings, error) {
		s, err := server.Settings(ctx)
		return s.Storage.Archive, err
	}}
	if err := server.First(ctx, env("JIRIS_INITIAL_SETTINGS", filepath.Join(data, "initial-settings.json"))); err != nil {
		return err
	}
	watcher, err := eventsOf(ctx, server, manager, db, data, &settingsCache, &alertsPtr)
	if err != nil {
		return err
	}
	settings, err := server.Settings(ctx)
	if err != nil {
		return err
	}
	if err := server.ApplySettings(settings); err != nil {
		slog.Error("cannot hand over the settings", "error", err)
	}
	address := env("JIRIS_LISTEN", ":8480")
	server.WebRTC = &cameras.WebRTC{Manager: manager,
		Stun: func() []string { // nobody outside hears of this box before its owner wants that
			if s, err := server.Settings(ctx); err == nil && s.Remote.Enabled && s.Remote.Stun != "" {
				return []string{s.Remote.Stun}
			}
			return nil
		},
		Allowed: func(token, cameraID string) bool {
			s, err := who.ByID(ctx, token)
			return err == nil && s.Sees(cameraID)
		}}
	if err := server.WebRTC.Open(); err != nil {
		slog.Error("no WebRTC, the apps use HLS", "error", err)
	}
	local := os.Getenv("JIRIS_LOCAL_SOCKET")
	tunnel := os.Getenv("JIRIS_TUNNEL_SOCKET")
	display, displayExplicit := displaySocketPath()
	if display != "" && (display == local || display == tunnel) {
		slog.Error("display socket cannot share a path with local or tunnel socket", "path", display)
		display = ""
	}
	web := &http.Server{Handler: server.Handler(), ConnContext: api.Entrance(local, display),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	go everyMinute(ctx, server)
	go manager.RunArchive(ctx, func(ctx context.Context) (model.StorageSettings, error) {
		s, err := server.Settings(ctx)
		return s.Storage, err
	})
	failed := make(chan error, 5)
	listen := net.ListenConfig{Control: shortQueue}
	listener, err := listen.Listen(ctx, "tcp", address)
	if err != nil {
		stop()
		manager.Wait()
		return err
	}
	go func() { failed <- web.Serve(listener) }()
	if secure, err := listen.Listen(ctx, "tcp", secureAddress); err != nil {
		slog.Error("phones at home have no direct way", "error", err)
	} else {
		go func() {
			failed <- web.Serve(tls.NewListener(secure, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}))
		}()
	}
	type unixEndpoint struct {
		path     string
		mode     os.FileMode
		optional bool
	}
	endpoints := []unixEndpoint{
		{path: tunnel, mode: 0o660},                              // cloudflared is in group jiris
		{path: local, mode: 0o600},                               // root and jiris only
		{path: display, mode: 0o660, optional: !displayExplicit}, // jiris-display group via setgid /run/jiris-display
	}
	for _, ep := range endpoints {
		if ep.path == "" {
			continue
		}
		socket, err := listenUnix(ep.path, ep.mode)
		if err != nil {
			if ep.optional && errors.Is(err, os.ErrNotExist) {
				slog.Debug("skipping default display socket", "path", ep.path, "error", err)
			} else {
				slog.Error("no socket", "path", ep.path, "error", err)
			}
			continue
		}
		go func() { failed <- web.Serve(socket) }()
	}
	slog.Info("jirisd runs", "version", version, "address", listener.Addr().String())
	select {
	case err := <-failed:
		if !errors.Is(err, http.ErrServerClosed) {
			stop()
			manager.Wait()
			return err
		}
	case <-ctx.Done():
	}
	// Recordings end first. Then the apps may finish what they load.
	manager.Wait()
	watcher.Wait()
	end, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	web.Shutdown(end)
	return nil
}

// shortQueue keeps little in the kernel that a phone did not take yet. Then the recorder sees that a phone
// is slow, and leaves out old pictures. Otherwise live video would come later and later.
func shortQueue(_, _ string, c syscall.RawConn) error {
	return c.Control(func(fd uintptr) { setNotSent(int(fd), 128<<10) })
}

const defaultDisplaySocket = "/run/jiris-display/display.sock"

func displaySocketPath() (path string, explicit bool) {
	if v, ok := os.LookupEnv("JIRIS_DISPLAY_SOCKET"); ok {
		return v, true
	}
	return defaultDisplaySocket, false
}

// listenUnix opens a socket that nobody else can use, not even for the moment before its mode is set.
func listenUnix(path string, mode os.FileMode) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	old := syscall.Umask(0o177)
	socket, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil {
		socket.Close()
		return nil, err
	}
	return socket, nil
}

// settingsBox serializes reads and updates of the cached box settings so overlapping
// updates and lazy initial loads cannot overwrite newer settings with stale values.
type settingsBox struct {
	mu    sync.RWMutex
	value *model.Settings
}

func (b *settingsBox) set(s model.Settings) {
	b.mu.Lock()
	copy := s
	b.value = &copy
	b.mu.Unlock()
}

func (b *settingsBox) get(ctx context.Context, load func(context.Context) (model.Settings, error)) (model.Settings, error) {
	b.mu.RLock()
	if b.value != nil {
		s := *b.value
		b.mu.RUnlock()
		return s, nil
	}
	b.mu.RUnlock()

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.value != nil {
		return *b.value, nil
	}
	s, err := load(ctx)
	if err == nil {
		copy := s
		b.value = &copy
	}
	return s, err
}

// eventsOf starts everything that looks at pictures or acts on them. Recording does not need any of it.
func eventsOf(ctx context.Context, server *api.Server, manager *cameras.Manager, db *store.Store, data string, settingsCache *settingsBox, alertsPtr *atomic.Pointer[alert.Alerts]) (*watch.Watcher, error) {
	server.Detector = &detect.Client{Path: env("JIRIS_DETECT_SOCKET", "/run/jiris-detect/detect.sock"), Order: func() ([]string, string) {
		d, err := server.Detection(ctx)
		if err != nil {
			slog.Error("cannot read the detection settings", "error", err)
		}
		return d.Order, d.Model
	}}
	go server.Detector.Run(ctx)
	server.Strips = &strip.Strips{Folder: filepath.Join(manager.Folder, "strips")}
	watcher := &watch.Watcher{Store: db, Cameras: manager, Detector: server.Detector, Folder: filepath.Join(data, "events"), Strips: server.Strips}
	alerts := &alert.Alerts{
		Store:  db,
		Access: server.Access,
		Settings: func(ctx context.Context) (model.Settings, error) {
			return settingsCache.get(ctx, server.Settings)
		},
		Profile: server.Profile,
		Picture: watcher.Picture,
	}
	alerts.Init()
	alertsPtr.Store(alerts)
	go alerts.Run(ctx)
	watcher.Notify = func(kind string, e model.Event) {
		e = eventToSend(ctx, db, e)
		server.Events.Send("event."+kind, e.CameraID, e)
		alerts.Add(kind, e)
	}
	server.Watcher, server.Alerts = watcher, alerts
	if err := watcher.Start(ctx); err != nil {
		return nil, err
	}
	server.Exports = &export.Exports{Store: db, Cameras: manager, Folder: filepath.Join(manager.Folder, "exports")}
	if err := server.Exports.Init(); err != nil { // the disk of the recordings can be broken, and the owner has to see that in the app
		slog.Error("no exports", "error", err)
	}
	go server.Exports.Run(ctx)
	return watcher, nil
}

// eventToSend reloads the persisted event so watcher updates keep user-set
// flags (starred, reviewed, note) when broadcast over SSE.
func eventToSend(ctx context.Context, db *store.Store, e model.Event) model.Event {
	if stored, err := db.Event(context.WithoutCancel(ctx), e.ID); err == nil {
		return stored
	}
	return e
}

// everyMinute follows the schedule of the profiles, deletes what nobody needs, and tells the owner of problems.
func everyMinute(ctx context.Context, server *api.Server) {
	clock := time.NewTicker(time.Minute)
	defer clock.Stop()
	for {
		if err := server.Tidy(ctx); err != nil && ctx.Err() == nil {
			slog.Error("the work of each minute failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-clock.C:
		}
	}
}

// handOver writes what the updater and jiris-apply, which run as root, need from the settings.
func handOver(data string, s model.Settings) error {
	type tunnel struct {
		Enabled bool   `json:"enabled"`
		Token   string `json:"token"`
	}
	return errors.Join(
		writeJSON(filepath.Join(data, "update-policy.json"), s.Updates),
		writeJSON(filepath.Join(data, "system.json"), map[string]any{
			"timezone": s.Timezone,
			"tunnel":   tunnel{s.Remote.Enabled, s.Remote.TunnelToken},
			"display":  s.Display,
		}))
}

// writeJSON replaces a file at once, and only when it changes, because systemd watches it.
func writeJSON(path string, v any) error {
	text, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, text) {
		return nil
	}
	return safefile.Replace(path, text, 0o600)
}
