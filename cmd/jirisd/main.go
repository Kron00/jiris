// Command jirisd is the recorder: it reads the cameras, records them and answers the apps.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/api"
	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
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
	manager := &cameras.Manager{Store: db, Folder: env("JIRIS_RECORDINGS", "/srv/jiris/recordings"), Changed: func(id string, s model.Status) {
		events.Send("camera.status", id, map[string]any{"id": id, "status": s})
	}}
	if err := manager.Start(ctx); err != nil {
		return err
	}
	name, _ := os.Hostname()
	server := &http.Server{
		Addr:              env("JIRIS_LISTEN", ":8480"),
		Handler:           (&api.Server{Version: version, BoxName: name, Store: db, Access: who, Cameras: manager, Events: events}).Handler(),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
	}
	go func() {
		clean := time.NewTicker(time.Minute)
		defer clean.Stop()
		for {
			if err := manager.Clean(ctx, 5, nil, manager.Used); err != nil && ctx.Err() == nil {
				slog.Error("cannot delete old recordings", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-clean.C:
			}
		}
	}()
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	slog.Info("jirisd runs", "version", version, "address", server.Addr)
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
	end, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	server.Shutdown(end)
	return nil
}
