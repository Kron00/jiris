package api

import (
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

func small(r *http.Request) bool { return r.URL.Query().Get("stream") == "sub" }

func (a *Server) mediaToken(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	token, until, err := a.Access.MediaToken(r.Context(), s)
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]any{"token": token, "expires_at": until.UTC()})
}

func (a *Server) liveHLS(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	return a.Cameras.ServeHLS(w, r, id, small(r))
}

func (a *Server) startCall(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	offer, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	call, answer, err := a.WebRTC.Call(r.Context(), s.TokenID, id, small(r), string(offer))
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/cameras/"+id+"/live/whep/"+call)
	w.Header().Set("Content-Type", "application/sdp")
	w.WriteHeader(http.StatusCreated)
	_, err = io.WriteString(w, answer)
	return err
}

func (a *Server) endCall(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	if err := a.WebRTC.HangUp(r.PathValue("call"), s.TokenID); err != nil {
		return err
	}
	return none(w)
}

func (a *Server) snapshot(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id, q := r.PathValue("id"), r.URL.Query()
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	width := 0
	if text := q.Get("width"); text != "" {
		var err error
		if width, err = strconv.Atoi(text); err != nil || width < 64 || width > 3840 {
			return &model.Invalid{Code: "invalid", Field: "width", Message: "use a width from 64 to 3840"}
		}
	}
	var at time.Time
	if text := q.Get("at"); text != "" {
		var err error
		if at, err = time.Parse(time.RFC3339, text); err != nil {
			return &model.Invalid{Code: "invalid", Field: "at", Message: "use a time such as 2027-01-01T12:00:00Z"}
		}
	}
	picture, err := a.Cameras.Snapshot(r.Context(), id, width, at)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/jpeg")
	_, err = w.Write(picture)
	return err
}

var mediaPath = regexp.MustCompile(`^/api/v1/(cameras/[^/]+/(live|recording)/.+|events/[^/]+/thumbnail)$`)

// forMedia lets a player in that cannot send a header: its address has a media token.
func forMedia(r *http.Request) string {
	if r.Method != http.MethodGet && r.Method != http.MethodHead || !mediaPath.MatchString(r.URL.Path) {
		return ""
	}
	return r.URL.Query().Get("access_token")
}
