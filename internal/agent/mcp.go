package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const instructions = `JIris records cameras and finds people, cars and animals. These tools are its whole API, the same one that the app uses.
Read before you change: listCameras, getSettings, listProfiles, listAlertRules. An update names only the fields that change; a list such as zones or actions is replaced as a whole.
Points and boxes go from 0 to 1, from the top left. getSnapshot and getEventThumbnail give a picture. Times are RFC 3339, in UTC.
Each change is in listChanges and can be taken back with undoChange. getSystem lists problems.`

// Handler is the MCP server. api answers the requests, and checks the token of each one.
func Handler(version string, api http.Handler) http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "jiris", Version: version}, &mcp.ServerOptions{Instructions: instructions})
	for _, op := range Operations() {
		schema, err := json.Marshal(op.Input)
		if err != nil {
			panic(err)
		}
		destroys := op.Method == "DELETE" || op.ID == "startUpdate"
		server.AddTool(&mcp.Tool{Name: op.ID, Description: fmt.Sprintf("%s %s. %s", op.Method, op.Path, op.Summary), InputSchema: json.RawMessage(schema),
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: op.Method == "GET", DestructiveHint: &destroys, IdempotentHint: op.Method != "POST"}},
			func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				input := object{}
				if len(r.Params.Arguments) > 0 {
					if err := json.Unmarshal(r.Params.Arguments, &input); err != nil {
						return problem(err.Error()), nil
					}
				}
				answer, err := op.Call(ctx, inside(ctx, api, r), input)
				if err != nil {
					return problem(err.Error()), nil
				}
				return result(answer), nil
			})
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

type fromKey struct{}

// From remembers the request that came in, because the API looks at who sent it.
func From(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), fromKey{}, r))
}

// inside gives the request to the API in this program, as if it came from the same place with the same token.
func inside(ctx context.Context, api http.Handler, call *mcp.CallToolRequest) Do {
	return func(r *http.Request) (*http.Response, error) {
		if from, ok := ctx.Value(fromKey{}).(*http.Request); ok {
			r.RemoteAddr, r.TLS = from.RemoteAddr, from.TLS
		}
		if call.Extra != nil {
			r.Header.Set("Authorization", call.Extra.Header.Get("Authorization"))
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		return w.Result(), nil
	}
}

func problem(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func result(a Answer) *mcp.CallToolResult {
	switch {
	case !a.OK():
		return problem(strings.TrimSpace(string(a.Body)))
	case strings.HasPrefix(a.Type, "image/"):
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: a.Body, MIMEType: a.Type}}}
	case len(a.Body) == 0:
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.TrimSpace(string(a.Body))}}}
}
