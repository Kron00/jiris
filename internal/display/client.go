package display

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultDisplaySocket is the restricted read-only Unix socket served by jirisd.
const DefaultDisplaySocket = "/run/jiris-display/display.sock"

// CameraInfo mirrors the view-only camera summary returned by GET /api/v1/display/state.
type CameraInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Online     bool   `json:"online"`
	SubWidth   int    `json:"sub_width"`
	SubHeight  int    `json:"sub_height"`
	MainWidth  int    `json:"main_width"`
	MainHeight int    `json:"main_height"`
}

// DisplayState mirrors GET /api/v1/display/state and SSE "event: state".
type DisplayState struct {
	Mode       string       `json:"mode"`
	SetupReady bool         `json:"setup_ready"`
	Cameras    []CameraInfo `json:"cameras"`
	LastWakeAt *time.Time   `json:"last_wake_at"`
}

// WakeEvent mirrors SSE "event: wake".
// Do NOT assume CameraID is present in the current enabled camera list.
type WakeEvent struct {
	CameraID string    `json:"camera_id"`
	Label    string    `json:"label"`
	At       time.Time `json:"at"`
}

// ServerEvent is emitted by Client.Subscribe on state snapshots, state updates, or wake events.
type ServerEvent struct {
	State *DisplayState
	Wake  *WakeEvent
}

// Client talks strictly to jirisd's restricted local display Unix socket.
type Client struct {
	SocketPath     string
	KeepaliveLimit time.Duration // max silence on SSE stream before reconnecting; default 65s
	httpClient     *http.Client
	streamClient   *http.Client
}

// NewClient creates a display socket client for socketPath (defaults to DefaultDisplaySocket).
func NewClient(socketPath string) *Client {
	if socketPath == "" {
		socketPath = DefaultDisplaySocket
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := func() *http.Transport {
		return &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socketPath)
			},
			DisableCompression: true,
		}
	}
	return &Client{
		SocketPath:     socketPath,
		KeepaliveLimit: 65 * time.Second,
		httpClient: &http.Client{
			Transport: transport(),
			Timeout:   10 * time.Second,
		},
		streamClient: &http.Client{
			Transport: transport(),
		},
	}
}

// State fetches GET /api/v1/display/state.
func (c *Client) State(ctx context.Context) (DisplayState, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/v1/display/state", nil)
	if err != nil {
		return DisplayState{}, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return DisplayState{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return DisplayState{}, fmt.Errorf("display/state status %d", resp.StatusCode)
	}
	var st DisplayState
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&st); err != nil {
		return DisplayState{}, err
	}
	return st, nil
}

// OpenLiveStream opens GET /api/v1/cameras/{id}/live/stream?stream=sub|main on display.sock.
func (c *Client) OpenLiveStream(ctx context.Context, cameraID, stream string) (io.ReadCloser, error) {
	if stream != "main" {
		stream = "sub"
	}
	rawURL := "http://localhost/api/v1/cameras/" + url.PathEscape(cameraID) + "/live/stream?stream=" + stream
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.streamClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("live stream %s (%s) status %d", cameraID, stream, resp.StatusCode)
	}
	return resp.Body, nil
}

// Subscribe maintains the SSE connection to /api/v1/display/events and delivers state
// snapshots and wake events to out until ctx is cancelled.
//
// Ordering invariant (required so no state transition is ever missed):
// On initial connect and on EVERY reconnect, GET /api/v1/display/events is opened
// and acknowledged BEFORE GET /api/v1/display/state is fetched, and buffered SSE
// events are then delivered strictly after the state snapshot.
func (c *Client) Subscribe(ctx context.Context, out chan<- ServerEvent) {
	backoff := 200 * time.Millisecond
	for ctx.Err() == nil {
		started := time.Now()
		err := c.subscribeOnce(ctx, out)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Debug("display socket disconnected", "socket", c.SocketPath, "error", err)
		}
		if time.Since(started) > 10*time.Second {
			backoff = 200 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (c *Client) subscribeOnce(ctx context.Context, out chan<- ServerEvent) error {
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Step 1: Open GET /api/v1/display/events FIRST so the server joins us to its
	// event broadcast before we read /api/v1/display/state.
	req, err := http.NewRequestWithContext(subCtx, http.MethodGet, "http://localhost/api/v1/display/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("display/events status %d", resp.StatusCode)
	}

	// Wait for the server's initial comment/line (": hello") confirming subscription
	// before calling GET /api/v1/display/state.
	reader := bufio.NewReaderSize(resp.Body, 64<<10)
	if err := waitSSEHandshake(subCtx, resp.Body, reader, 10*time.Second); err != nil {
		return err
	}

	// Step 2: Load authoritative state AFTER events stream is subscribed.
	st, err := c.State(subCtx)
	if err != nil {
		return err
	}
	select {
	case out <- ServerEvent{State: &st}:
	case <-subCtx.Done():
		return subCtx.Err()
	}

	// Step 3: Stream all subsequent SSE events (including any queued during step 2).
	limit := c.KeepaliveLimit
	if limit <= 0 {
		limit = 65 * time.Second
	}
	return readSSE(subCtx, resp.Body, reader, limit, out)
}

func waitSSEHandshake(ctx context.Context, body io.Closer, reader *bufio.Reader, timeout time.Duration) error {
	timer := time.AfterFunc(timeout, func() { _ = body.Close() })
	defer timer.Stop()
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		// Blank line terminates the initial ": hello\n\n" comment block.
		if strings.TrimRight(line, "\r\n") == "" {
			return nil
		}
	}
}

func readSSE(ctx context.Context, body io.Closer, reader *bufio.Reader, keepaliveLimit time.Duration, out chan<- ServerEvent) error {
	timer := time.AfterFunc(keepaliveLimit, func() { _ = body.Close() })
	defer timer.Stop()

	var eventName string
	var dataLines []string

	flushEvent := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		name := eventName
		eventName = ""
		dataLines = dataLines[:0]

		switch name {
		case "state":
			var st DisplayState
			if err := json.Unmarshal([]byte(payload), &st); err != nil {
				slog.Debug("ignoring malformed display state event", "error", err)
				return nil
			}
			select {
			case out <- ServerEvent{State: &st}:
			case <-ctx.Done():
				return ctx.Err()
			}
		case "wake":
			var w WakeEvent
			if err := json.Unmarshal([]byte(payload), &w); err != nil {
				slog.Debug("ignoring malformed display wake event", "error", err)
				return nil
			}
			select {
			case out <- ServerEvent{Wake: &w}:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				_ = flushEvent()
			}
			return err
		}
		timer.Reset(keepaliveLimit)
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if err := flushEvent(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			// Keepalive comment.
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventName = value
		case "data":
			dataLines = append(dataLines, value)
		}
	}
}
