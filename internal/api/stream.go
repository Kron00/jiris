package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/access"
)

// Stream sends what happens to all apps that listen.
type Stream struct {
	mutex sync.Mutex
	next  int
	apps  map[int]chan message
}

type message struct {
	name, cameraID string
	data           []byte
}

func NewStream() *Stream { return &Stream{apps: map[int]chan message{}} }

// Send never waits. An app that does not keep up is disconnected, and then loads everything again.
func (s *Stream) Send(name, cameraID string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for id, app := range s.apps {
		select {
		case app <- message{name, cameraID, data}:
		default:
			close(app)
			delete(s.apps, id)
		}
	}
}

func (s *Stream) join() (chan message, func()) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	id, app := s.next, make(chan message, 64)
	s.next++
	s.apps[id] = app
	return app, func() {
		s.mutex.Lock()
		defer s.mutex.Unlock()
		delete(s.apps, id)
	}
}

func (a *Server) openStream(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	messages, leave := a.Events.join()
	defer leave()
	out := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, ": hello\n\n")
	if err := out.Flush(); err != nil {
		return nil
	}
	beat := time.NewTicker(20 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case m, ok := <-messages:
			if !ok {
				return nil
			}
			if m.cameraID != "" && !s.Sees(m.cameraID) {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.name, m.data)
		case <-beat.C:
			// The phone can lose its access while it listens.
			token := r.Header.Get("Authorization")
			if _, err := a.Access.Check(r.Context(), token[min(len("Bearer "), len(token)):]); err != nil {
				return nil
			}
			fmt.Fprint(w, ": still here\n\n")
		}
		out.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if err := out.Flush(); err != nil {
			return nil
		}
	}
}
