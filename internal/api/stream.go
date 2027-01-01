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
	// Beat is how often a connection shows that it lives, and looks if its phone may still listen.
	Beat time.Duration

	mutex sync.Mutex
	next  int
	apps  map[int]chan message
}

type message struct {
	name, cameraID string
	data           []byte
	displayOnly    bool
}

func NewStream() *Stream { return &Stream{Beat: 20 * time.Second, apps: map[int]chan message{}} }

// Send never waits. An app that does not keep up is disconnected, and then loads everything again.
func (s *Stream) Send(name, cameraID string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.broadcast(message{name: name, cameraID: cameraID, data: data})
}

// SendDisplay notifies display-socket SSE subscribers without sending anything on the public /stream.
func (s *Stream) SendDisplay(name, cameraID string) {
	s.broadcast(message{name: name, cameraID: cameraID, displayOnly: true})
}

func (s *Stream) broadcast(m message) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for id, app := range s.apps {
		select {
		case app <- m:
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
	beat := time.NewTicker(a.Events.Beat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case m, ok := <-messages:
			if !ok {
				return nil
			}
			if m.displayOnly {
				continue
			}
			if m.cameraID != "" && !s.Sees(m.cameraID) {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.name, m.data)
		case <-beat.C:
			// The phone can lose its access, or some of its cameras, while it listens.
			if s.TokenID != "" { // root on this PC has no token
				now, err := a.Access.ByID(r.Context(), s.TokenID)
				if err != nil {
					return nil
				}
				s = now
			}
			fmt.Fprint(w, ": still here\n\n")
		}
		out.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if err := out.Flush(); err != nil {
			return nil
		}
	}
}
