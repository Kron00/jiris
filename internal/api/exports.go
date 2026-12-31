package api

import (
	"errors"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/export"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

func (a *Server) listExports(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	all, err := a.Store.Exports(r.Context())
	if err != nil {
		return err
	}
	list := []model.Export{}
	for _, e := range all {
		if s.Sees(e.CameraID) {
			a.Exports.Progress(&e)
			list = append(list, e)
		}
	}
	return reply(w, 200, list)
}

func (a *Server) createExport(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in struct {
		CameraID  string    `json:"camera_id"`
		From      time.Time `json:"from"`
		To        time.Time `json:"to"`
		Timelapse int       `json:"timelapse"`
		Name      string    `json:"name"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	var c model.Camera
	if !s.Sees(in.CameraID) || a.Store.Get(r.Context(), store.Cameras, in.CameraID, &c) != nil {
		return &model.Invalid{Code: "invalid", Field: "camera_id", Message: "there is no such camera"}
	}
	in.Timelapse = max(in.Timelapse, 1)
	if !in.From.Before(in.To) || in.To.Sub(in.From) > 25*time.Hour {
		return &model.Invalid{Code: "invalid", Field: "to", Message: "to is later than from, by a day or less"}
	}
	if in.Timelapse > 600 {
		return &model.Invalid{Code: "invalid", Field: "timelapse", Message: "use a number from 1 to 600"}
	}
	if len([]rune(in.Name)) > 100 {
		return &model.Invalid{Code: "invalid", Field: "name", Message: "use 100 characters or less"}
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name == "" {
		in.Name = c.Name + " " + in.From.UTC().Format("2006-01-02 15.04.05")
	}
	e := model.Export{ID: store.NewID(), Name: in.Name, CameraID: c.ID, UserID: s.User.ID, From: in.From.UTC(), To: in.To.UTC(), Timelapse: in.Timelapse, State: "working", CreatedAt: time.Now().UTC()}
	err := a.Exports.Add(r.Context(), &e)
	if errors.Is(err, export.ErrBusy) {
		return fail(http.StatusTooManyRequests, "too_many_exports", "wait until the exports before are ready")
	}
	if errors.Is(err, export.ErrFull) {
		return fail(http.StatusConflict, "exports_full", "exports can use a fifth of the disk, so delete some first")
	}
	if err != nil {
		return err
	}
	return reply(w, 202, e)
}

func (a *Server) export(r *http.Request, s *access.Session) (model.Export, error) {
	e, err := a.Store.Export(r.Context(), r.PathValue("id"))
	if err == nil && !s.Sees(e.CameraID) {
		err = store.ErrNotFound
	}
	a.Exports.Progress(&e)
	return e, err
}

func (a *Server) getExport(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	e, err := a.export(r, s)
	if err != nil {
		return err
	}
	return reply(w, 200, e)
}

func (a *Server) deleteExport(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	e, err := a.export(r, s)
	if err != nil {
		return err
	}
	if e.UserID != s.User.ID && !s.Can("operator") {
		return model.ErrForbidden
	}
	if err := a.Exports.Delete(r.Context(), e.ID); err != nil {
		return err
	}
	return none(w)
}

func (a *Server) downloadExport(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	e, err := a.export(r, s)
	if err != nil {
		return err
	}
	if e.State != "ready" {
		return fail(http.StatusConflict, "not_ready", "the file is not ready")
	}
	file, err := os.Open(a.Exports.Path(e.ID))
	if err != nil {
		return store.ErrNotFound
	}
	defer file.Close()
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": strings.NewReplacer("/", "-", "\\", "-", ":", ".").Replace(e.Name) + ".mp4"}))
	http.ServeContent(w, r, "", e.CreatedAt, file)
	return nil
}
