package api

import (
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/direct"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

// The most direct streams of the whole box, and of one phone, so that one cannot keep the others out.
const maxStreams, maxOwnStreams = 512, 64

// watching counts a stream until done is called.
func (a *Server) watching(s *access.Session) (done func(), err error) {
	return a.watchingOwner(s.TokenID)
}

func (a *Server) watchingOwner(owner string) (done func(), err error) {
	a.streaming.Lock()
	defer a.streaming.Unlock()
	if a.streams == nil {
		a.streams = map[string]int{}
	}
	all := 0
	for _, n := range a.streams {
		all += n
	}
	if all >= maxStreams || a.streams[owner] >= maxOwnStreams {
		return nil, cameras.ErrBusy
	}
	a.streams[owner]++
	return func() {
		a.streaming.Lock()
		defer a.streaming.Unlock()
		if a.streams[owner]--; a.streams[owner] <= 0 {
			delete(a.streams, owner)
		}
	}, nil
}

// may says, while a long answer goes on, if its token still sees the camera.
func (a *Server) may(r *http.Request, s *access.Session, camera string) func() bool {
	return func() bool {
		if s.TokenID == "" { // root on this PC
			return true
		}
		now, err := a.Access.ByID(r.Context(), s.TokenID)
		return err == nil && now.Sees(camera)
	}
}

// sent ends a direct stream. An error that comes later cannot be an answer any more: the body just ends.
func sent(w *direct.Writer, r *http.Request, err error) error {
	if err == nil || !w.Begun() {
		return err
	}
	if r.Context().Err() == nil {
		slog.Debug("a stream ended", "path", r.URL.Path, "error", err)
	}
	return nil
}

func (a *Server) streamLive(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	return a.serveLiveStream(w, r, id, s.TokenID, a.may(r, s, id))
}

func (a *Server) serveLiveStream(w http.ResponseWriter, r *http.Request, id, owner string, allowed func() bool) error {
	sound, err := optional("audio", r.URL.Query().Get("audio"))
	if err != nil {
		return err
	}
	done, err := a.watchingOwner(owner)
	if err != nil {
		return err
	}
	defer done()
	out := direct.New(w)
	return sent(out, r, a.Cameras.StreamLive(r.Context(), out, id, small(r), sound != nil && *sound, allowed))
}

func (a *Server) streamRecording(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id, q := r.PathValue("id"), r.URL.Query()
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	p := cameras.Play{Speed: 1}
	var err error
	if p.From, err = time.Parse(time.RFC3339, q.Get("from")); err != nil {
		return &model.Invalid{Code: "invalid", Field: "from", Message: "use a time such as 2027-01-01T12:00:00Z"}
	}
	if text := q.Get("speed"); text != "" {
		if p.Speed, err = strconv.ParseFloat(text, 64); err != nil || !(p.Speed >= 1 && p.Speed <= 16) {
			return &model.Invalid{Code: "invalid", Field: "speed", Message: "use a speed from 1 to 16"}
		}
	}
	for name, to := range map[string]*bool{"still": &p.Still, "audio": &p.Sound} {
		yes, err := optional(name, q.Get(name))
		if err != nil {
			return err
		}
		*to = yes != nil && *yes
	}
	done, err := a.watching(s)
	if err != nil {
		return err
	}
	defer done()
	out := direct.New(w)
	return sent(out, r, a.Cameras.StreamRecording(r.Context(), out, id, p, a.may(r, s, id)))
}

const maxPictures = 2000

func (a *Server) getStrip(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	from, to, err := timeRange(r)
	if err != nil {
		return err
	}
	every := 60
	if text := r.URL.Query().Get("every"); text != "" {
		if every, err = strconv.Atoi(text); err != nil || every < 2 || every > 3600 {
			return &model.Invalid{Code: "invalid", Field: "every", Message: "use 2 to 3600 seconds"}
		}
	}
	width := 0
	if text := r.URL.Query().Get("width"); text != "" {
		if width, err = strconv.Atoi(text); err != nil || width < 64 || width > 480 {
			return &model.Invalid{Code: "invalid", Field: "width", Message: "use a width from 64 to 480"}
		}
	}
	bucket, quality := stripThumbWidth(width)
	step := time.Duration(every) * time.Second
	if to.Sub(from) > maxPictures*step {
		return &model.Invalid{Code: "range_too_long", Field: "to", Message: "ask for 2000 pictures or less"}
	}
	var camera model.Camera
	if err := a.Store.Get(r.Context(), store.Cameras, id, &camera); err != nil {
		return err
	}
	// Only what is recorded: a camera that keeps only events must not show the rest here.
	recorded, err := a.Cameras.Recorded(r.Context(), id, from.Add(-time.Minute), to.Add(time.Minute))
	if err != nil {
		return err
	}
	out := direct.New(w)
	wanted := func(at time.Time) bool {
		i, _ := slices.BinarySearchFunc(recorded, at, func(one store.Range, at time.Time) int { return one.To.Add(time.Second).Compare(at) })
		return i < len(recorded) && !recorded[i].From.Add(-time.Second).After(at)
	}
	sentCount := 0
	err = a.Strips.Read(id, from, to, step, wanted, func(at time.Time, jpeg []byte) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		data := jpeg
		if bucket > 0 {
			if err := a.resizer.acquire(r.Context()); err != nil {
				return err
			}
			data, _ = downscaleJPEG(jpeg, bucket, quality)
			a.resizer.release()
		}
		if err := out.Put(direct.Small, direct.Key, at, data); err != nil {
			return err
		}
		sentCount++
		if sentCount == 1 || sentCount%4 == 0 {
			return out.Flush()
		}
		return nil
	})
	if err == nil && !out.Begun() {
		w.Header().Set("Content-Type", direct.Type)
		w.WriteHeader(http.StatusOK)
	}
	if err == nil {
		err = out.Flush()
	}
	return sent(out, r, err)
}
