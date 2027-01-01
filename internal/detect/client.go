// Package detect talks to jiris-detect, the process that finds objects in pictures. It can be
// missing, crash or restart at any time. Then there is only motion, and recording never notices.
package detect

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"
)

// ErrGone says that no detector works right now.
var ErrGone = errors.New("no detector")

// maxLine is far more than the longest answer.
const maxLine = 1 << 20

// Box is one object. Its numbers are 0 to 1: left, top, width, height.
type Box struct {
	Label string     `json:"label"`
	Score float64    `json:"score"`
	Box   [4]float64 `json:"box"`
}

// Detector is one accelerator, or the CPU.
type Detector struct {
	ID      string  `json:"id"`
	Kind    string  `json:"kind"`
	Name    string  `json:"name"`
	State   string  `json:"state"`
	Problem *string `json:"problem"`
	MS      float64 `json:"ms"`
}

// Status is what the detector process says about itself.
type Status struct {
	Active    string     `json:"active"`
	Model     string     `json:"model"`
	Width     int        `json:"width"`
	Height    int        `json:"height"`
	Labels    []string   `json:"labels"`
	Detectors []Detector `json:"detectors"`
}

// Client keeps one connection for all cameras.
type Client struct {
	Path string
	// Order of the kinds of detectors, best first, and the model. Both can be empty.
	Order func() (order []string, model string)

	mutex   sync.Mutex
	conn    net.Conn
	status  Status
	next    uint64
	waiting map[uint64]chan answer
	slots   chan struct{}
	once    sync.Once
}

type answer struct {
	ID    *uint64 `json:"id"`
	Boxes []Box   `json:"boxes"`
	Error string  `json:"error"`
}

func (c *Client) init() {
	c.once.Do(func() { c.waiting, c.slots = map[uint64]chan answer{}, make(chan struct{}, 8) })
}

// Run connects again and again until ctx ends.
func (c *Client) Run(ctx context.Context) {
	c.init()
	for wait := time.Second; ctx.Err() == nil; {
		started := time.Now()
		err := c.serve(ctx)
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		if ctx.Err() == nil {
			slog.Debug("no detector", "error", err, "next_try", wait)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, 15*time.Second)
	}
}

func (c *Client) serve(ctx context.Context) error {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", c.Path)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	defer func() {
		conn.Close()
		c.mutex.Lock()
		defer c.mutex.Unlock()
		c.conn, c.status.Active = nil, ""
		for id, wait := range c.waiting {
			close(wait)
			delete(c.waiting, id)
		}
	}()
	lines := bufio.NewScanner(io.Reader(conn))
	lines.Buffer(nil, maxLine)
	for first := true; lines.Scan(); first = false {
		var a answer
		if err := json.Unmarshal(lines.Bytes(), &a); err != nil {
			return err
		}
		if a.ID == nil {
			var s Status
			if err := json.Unmarshal(lines.Bytes(), &s); err != nil {
				return err
			}
			if s.Width < 32 || s.Height < 32 || s.Width > 4096 || s.Height > 4096 {
				return errors.New("the detector wants a strange size")
			}
			c.mutex.Lock()
			c.status, c.conn = s, conn
			c.mutex.Unlock()
			slog.Info("detector", "active", s.Active, "model", s.Model)
			if first {
				c.Configure()
			}
			continue
		}
		c.mutex.Lock()
		if wait := c.waiting[*a.ID]; wait != nil {
			delete(c.waiting, *a.ID)
			wait <- a // has room for one
		}
		c.mutex.Unlock()
	}
	return errors.Join(errors.New("the detector went away"), lines.Err())
}

// Configure tells the detector which accelerator the owner prefers.
func (c *Client) Configure() {
	if c.Order == nil {
		return
	}
	order, model := c.Order()
	settings := map[string]any{"order": order, "model": nil}
	if model != "" {
		settings["model"] = model
	}
	line, _ := json.Marshal(map[string]any{"configure": settings})
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.conn != nil {
		c.send(append(line, '\n'))
	}
}

// send needs the mutex, so that two requests do not mix.
func (c *Client) send(parts ...[]byte) error {
	c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	bufs := net.Buffers(parts)
	if _, err := bufs.WriteTo(c.conn); err != nil {
		c.conn.Close()
		return ErrGone
	}
	return nil
}

// Status says which detectors there are. Active is "" when none works.
func (c *Client) Status() Status {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.status
}

// Find looks for objects in an RGB picture that has the size of the last status.
func (c *Client) Find(ctx context.Context, width, height int, rgb []byte) ([]Box, error) {
	c.init()
	select { // a camera that has to wait too long skips this picture
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	wait := make(chan answer, 1)
	c.mutex.Lock()
	if c.conn == nil || c.status.Active == "" || width != c.status.Width || height != c.status.Height || len(rgb) != width*height*3 {
		c.mutex.Unlock()
		return nil, ErrGone
	}
	c.next++
	id := c.next
	c.waiting[id] = wait
	var buf [64]byte
	header := append(buf[:0], `{"id":`...)
	header = strconv.AppendUint(header, id, 10)
	header = append(header, `,"width":`...)
	header = strconv.AppendInt(header, int64(width), 10)
	header = append(header, `,"height":`...)
	header = strconv.AppendInt(header, int64(height), 10)
	header = append(header, "}\n"...)
	err := c.send(header, rgb)
	c.mutex.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case a, ok := <-wait:
		if !ok {
			return nil, ErrGone
		}
		if a.Error != "" {
			return nil, errors.New(a.Error)
		}
		return a.Boxes, nil
	case <-ctx.Done():
		c.mutex.Lock()
		delete(c.waiting, id)
		c.mutex.Unlock()
		return nil, ctx.Err()
	}
}
