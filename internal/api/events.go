package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	"github.com/Kron00/jiris/internal/watch"
)

// visible limits a list of cameras to those that the session may see. nil means all.
func visible(s *access.Session, ids []string) []string {
	if s.User.CameraIDs == nil {
		if len(ids) == 0 {
			return nil
		}
		return ids
	}
	list := []string{}
	for _, id := range s.User.CameraIDs {
		if len(ids) == 0 || slices.Contains(ids, id) {
			list = append(list, id)
		}
	}
	return list
}

func optional(name, text string) (*bool, error) {
	switch text {
	case "":
		return nil, nil
	case "true", "false":
		yes := text == "true"
		return &yes, nil
	}
	return nil, &model.Invalid{Code: "invalid", Field: name, Message: "use true or false"}
}

func (a *Server) listEvents(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	q := r.URL.Query()
	f := store.EventFilter{CameraIDs: visible(s, q["camera"]), Labels: q["label"], Zone: q.Get("zone"), Limit: 50}
	for name, to := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if text := q.Get(name); text != "" {
			at, err := time.Parse(time.RFC3339, text)
			if err != nil {
				return &model.Invalid{Code: "invalid", Field: name, Message: "use a time such as 2027-01-01T12:00:00Z"}
			}
			*to = at
		}
	}
	var err error
	if f.Starred, err = optional("starred", q.Get("starred")); err != nil {
		return err
	}
	if f.Reviewed, err = optional("reviewed", q.Get("reviewed")); err != nil {
		return err
	}
	if text := q.Get("limit"); text != "" {
		if f.Limit, err = strconv.Atoi(text); err != nil || f.Limit < 1 || f.Limit > 200 {
			return &model.Invalid{Code: "invalid", Field: "limit", Message: "use a number from 1 to 200"}
		}
	}
	if text := q.Get("cursor"); text != "" {
		ms, id, _ := strings.Cut(text, "_")
		if f.BeforeMS, err = strconv.ParseInt(ms, 10, 64); err != nil || id == "" {
			return &model.Invalid{Code: "invalid", Field: "cursor", Message: "use next of the page before"}
		}
		f.BeforeID = id
	}
	events, err := a.Store.Events(r.Context(), f)
	if err != nil {
		return err
	}
	for i := range events {
		if err := a.hasRecording(r, &events[i]); err != nil {
			return err
		}
	}
	var next *string
	if len(events) == f.Limit {
		last := events[len(events)-1]
		text := strconv.FormatInt(last.StartedAt.UnixMilli(), 10) + "_" + last.ID
		next = &text
	}
	return reply(w, 200, map[string]any{"events": events, "next": next})
}

// hasRecording looks if the recording of an event is still there. It can be deleted before the event.
func (a *Server) hasRecording(r *http.Request, e *model.Event) (err error) {
	e.HasRecording, err = a.Cameras.HasRecording(r.Context(), e.CameraID, e.StartedAt)
	return err
}

func (a *Server) eventMeta(r *http.Request, s *access.Session) (model.Event, error) {
	e, err := a.Store.Event(r.Context(), r.PathValue("id"))
	if err != nil {
		return e, err
	}
	if !s.Sees(e.CameraID) {
		return e, store.ErrNotFound
	}
	return e, nil
}

func (a *Server) event(r *http.Request, s *access.Session) (model.Event, error) {
	e, err := a.eventMeta(r, s)
	if err != nil {
		return e, err
	}
	return e, a.hasRecording(r, &e)
}

func (a *Server) getEvent(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	e, err := a.event(r, s)
	if err != nil {
		return err
	}
	return reply(w, 200, e)
}

func (a *Server) updateEvent(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in struct {
		Starred  *bool   `json:"starred"`
		Reviewed *bool   `json:"reviewed"`
		Note     *string `json:"note"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	if in.Note != nil && len([]rune(*in.Note)) > 1000 {
		return &model.Invalid{Code: "invalid", Field: "note", Message: "use 1000 characters or less"}
	}
	e, err := a.event(r, s)
	if err != nil {
		return err
	}
	if err := a.Store.MarkEvent(r.Context(), e.ID, in.Starred, in.Reviewed, in.Note); err != nil {
		return err
	}
	if e, err = a.event(r, s); err != nil {
		return err
	}
	a.Events.Send("event.updated", e.CameraID, e)
	return reply(w, 200, e)
}

func (a *Server) deleteEvent(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	e, err := a.event(r, s)
	if err != nil {
		return err
	}
	if err := a.Store.DeleteEvent(r.Context(), e.ID); err != nil {
		return err
	}
	a.Watcher.Forget(e.ID)
	return none(w)
}

func (a *Server) thumbnail(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	e, err := a.eventMeta(r, s)
	if err != nil {
		return err
	}
	width := 0
	if text := r.URL.Query().Get("width"); text != "" {
		if width, err = strconv.Atoi(text); err != nil || width < 64 || width > 1920 {
			return &model.Invalid{Code: "invalid", Field: "width", Message: "use a width from 64 to 1920"}
		}
	}
	path := a.Watcher.Picture(e.ID)
	bucket, quality := eventThumbWidth(width)
	if bucket == 0 {
		file, err := os.Open(path)
		if err != nil {
			return store.ErrNotFound
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "image/jpeg")
		if e.EndedAt != nil && time.Since(info.ModTime()) > time.Minute { // it does not get better any more
			w.Header().Set("Cache-Control", "private, max-age=604800")
		}
		if box := watch.BoxOf(file); box != "" {
			w.Header().Set("Jiris-Box", box)
		}
		http.ServeContent(w, r, "", info.ModTime(), file)
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return store.ErrNotFound
		}
		return err
	}
	key := thumbKey{id: e.ID, modNano: info.ModTime().UnixNano(), size: info.Size(), width: bucket}
	data, box, err := a.thumbs.getOrLoad(r.Context(), key, &a.resizer, func(context.Context) ([]byte, string, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, "", store.ErrNotFound
			}
			return nil, "", err
		}
		out, _ := downscaleJPEG(raw, bucket, quality)
		return out, watch.BoxOfBytes(raw), nil
	})
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/jpeg")
	if e.EndedAt != nil && time.Since(info.ModTime()) > time.Minute { // it does not get better any more
		w.Header().Set("Cache-Control", "private, max-age=604800")
	}
	if box != "" {
		w.Header().Set("Jiris-Box", box)
	}
	http.ServeContent(w, r, "", info.ModTime(), bytes.NewReader(data))
	return nil
}
