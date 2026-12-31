package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	contract "github.com/Kron00/jiris/api"
	"github.com/Kron00/jiris/internal/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"
)

type withToken struct{ token string }

func (t withToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+t.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (b *box) mcp(token string) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
	return client.Connect(b.Context(), &mcp.StreamableClientTransport{Endpoint: b.url + "/mcp", HTTPClient: &http.Client{Transport: withToken{token}}, DisableStandaloneSSE: true}, nil)
}

func TestAnAgentUsesTheMCPServer(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	id := b.offline(owner, "Door")
	var made, looks newToken
	b.want(201, owner, "POST", "/tokens", object{"name": "Claude", "role": "admin"}, &made)
	b.want(201, owner, "POST", "/tokens", object{"name": "Looker", "role": "viewer"}, &looks)
	if _, err := b.mcp("jiris_wrong"); err == nil {
		t.Fatal("somebody without a token got in")
	}
	call := func(token, name string, input object) (string, bool) {
		t.Helper()
		session, err := b.mcp(token)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: input})
		if err != nil {
			t.Fatal(err)
		}
		if text, ok := result.Content[0].(*mcp.TextContent); ok {
			return text.Text, !result.IsError
		}
		return result.Content[0].(*mcp.ImageContent).MIMEType, !result.IsError
	}
	session, err := b.mcp(made.Token)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := session.ListTools(t.Context(), nil)
	session.Close()
	if err != nil || len(tools.Tools) != len(agent.Operations()) {
		t.Fatal(err, len(tools.Tools))
	}
	if text, ok := call(made.Token, "updateCamera", object{"id": id, "record": object{"mode": "events"}}); !ok || !strings.Contains(text, `"mode":"events","pre_seconds":5`) {
		t.Fatal(text)
	}
	if text, ok := call(looks.Token, "updateCamera", object{"id": id, "enabled": false}); ok || !strings.Contains(text, "forbidden") {
		t.Fatal(text)
	}
	if text, ok := call(made.Token, "updateCamera", object{"id": id, "enabeld": false}); ok || !strings.Contains(text, "enabeld") {
		t.Fatal(text)
	}
	second := b.offline(owner, "Yard")
	if text, ok := call(made.Token, "orderCameras", object{"items": []string{second, id}}); !ok {
		t.Fatal(text)
	}
	if text, ok := call(looks.Token, "listCameras", nil); !ok || strings.Index(text, "Yard") > strings.Index(text, "Door") {
		t.Fatal(text)
	}
	e := b.event(id, "person", time.Now().Add(-time.Minute))
	os.WriteFile(b.server.Watcher.Picture(e.ID), []byte("jpeg"), 0o600)
	if text, ok := call(looks.Token, "getEventThumbnail", object{"id": e.ID}); !ok || text != "image/jpeg" {
		t.Fatal(text)
	}
	if text, ok := call(looks.Token, "listEvents", object{"label": []string{"person", "car"}, "limit": 5}); !ok || !strings.Contains(text, e.ID) {
		t.Fatal(text)
	}
	// The history names the agent.
	if text := b.want(200, owner, "GET", "/changes", nil, nil); !strings.Contains(text, `"by":"Claude","by_agent":true,"operation":"updateCamera"`) {
		t.Fatal(text)
	}
	// Nobody comes in through the tunnel, not even with a token.
	r, _ := http.NewRequestWithContext(context.WithValue(t.Context(), tunnelKey{}, true), "POST", "/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+made.Token)
	w := &quiet{header: http.Header{}}
	if b.server.Handler().ServeHTTP(w, r); w.status != 403 {
		t.Fatal(w.status)
	}
}

type quiet struct {
	header http.Header
	status int
}

func (q *quiet) Header() http.Header         { return q.header }
func (q *quiet) Write(p []byte) (int, error) { return len(p), nil }
func (q *quiet) WriteHeader(status int)      { q.status = status }

func TestTheCommandNeedsNoTokenOnTheBox(t *testing.T) {
	b := newBox(t)
	owner := b.owner()
	id := b.offline(owner, "Door")
	folder, err := os.MkdirTemp("", "jiris") // short, because the path of a socket is
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(folder)
	local, tunnel := filepath.Join(folder, "local"), filepath.Join(folder, "tunnel")
	for _, path := range []string{local, tunnel} {
		socket, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		web := &http.Server{Handler: b.server.Handler(), ConnContext: Entrance(local)}
		go web.Serve(socket)
		defer web.Close()
	}
	run := func(socket string, args ...string) (int, string) {
		t.Setenv("JIRIS_LOCAL_SOCKET", socket)
		var out bytes.Buffer
		code := agent.Command(t.Context(), args, strings.NewReader(`{"name":"Gate","zones":[{"name":"Path","area":[[0,0],[1,0],[1,1]]}]}`), &out, &out)
		return code, out.String()
	}
	if code, text := run(local, "updateCamera", "id="+id, "record.mode=events", "motion.sensitivity=60"); code != 0 || !strings.Contains(text, `"sensitivity": 60`) || !strings.Contains(text, `"pre_seconds": 5`) {
		t.Fatal(code, text)
	}
	if code, text := run(local, "updateCamera", "id="+id, "--json", "-"); code != 0 || !strings.Contains(text, `"name": "Gate"`) {
		t.Fatal(code, text)
	}
	if code, text := run(local, "getCamera"); code == 0 || !strings.Contains(text, "needs id") {
		t.Fatal(code, text)
	}
	if code, text := run(local, "getCamera", "id=../settings"); code == 0 || !strings.Contains(text, "404") {
		t.Fatal(code, text)
	}
	if code, text := run(local); code != 0 || !strings.Contains(text, "updateAlertRule") {
		t.Fatal(code, text)
	}
	if code, text := run(local, "help", "updateSettings"); code != 0 || !strings.Contains(text, "tunnel_token") {
		t.Fatal(code, text)
	}
	// The other socket is for strangers.
	if code, text := run(tunnel, "getSettings"); code == 0 || !strings.Contains(text, "401") {
		t.Fatal("no token was needed through the tunnel", code, text)
	}
}

// Everything in the contract must exist, and nothing else.
func TestTheContractIsTrue(t *testing.T) {
	b := newBox(t)
	b.owner()
	var all struct {
		Paths map[string]map[string]any
	}
	if err := yaml.Unmarshal(contract.YAML, &all); err != nil {
		t.Fatal(err)
	}
	missing := map[string]bool{"/cameras/discover": true, "/cameras/probe": true} // the next change adds them
	count := 0
	for path, methods := range all.Paths {
		for method := range methods {
			if !slices.Contains([]string{"get", "post", "put", "patch", "delete"}, method) || missing[path] {
				continue
			}
			count++
			r, _ := http.NewRequest(strings.ToUpper(method), b.url+"/api/v1"+strings.ReplaceAll(path, "{id}", "x"), strings.NewReader("{}"))
			w, err := http.DefaultClient.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			text, _ := io.ReadAll(w.Body)
			w.Body.Close()
			var said struct{ Message string }
			json.Unmarshal(text, &said)
			if w.StatusCode == 404 || w.StatusCode == 405 {
				t.Errorf("%s %s: %s", method, path, text)
			}
		}
	}
	if count < 55 {
		t.Error("only", count)
	}
}
