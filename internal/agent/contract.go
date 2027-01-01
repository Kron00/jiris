// Package agent lets agents use the whole API: as an MCP server, and as the command jiris. Both are
// made from the contract, so that no setting can be forgotten.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	contract "github.com/Kron00/jiris/api"
	"gopkg.in/yaml.v3"
)

const prefix = "/api/v1"

// Not useful for an agent: they are for the player, the phone, or signing in.
var skipped = []string{"pair", "login", "logout", "setPush", "deletePush", "setPresence", "deletePresence", "createMediaToken", "getLocal", "startLive", "getLiveHls", "playRecording", "streamLive", "streamRecording", "getStrip", "openStream", "downloadExport"}

type object = map[string]any

// Operation is one line of the contract.
type Operation struct {
	ID, Method, Path, Summary string
	// Input is the JSON schema of all inputs together: of the path, of the query and of the body.
	Input object
	path  []string
	query []string
	// list is true when the body is a list. Its input is called items.
	list bool
}

// Operations reads the contract.
var Operations = sync.OnceValue(func() []Operation {
	var all object
	if err := yaml.Unmarshal(contract.YAML, &all); err != nil {
		panic(err) // a test reads it too
	}
	var list []Operation
	for path, methods := range all["paths"].(object) {
		methods := methods.(object)
		for method, what := range methods {
			if !slices.Contains([]string{"get", "post", "put", "patch", "delete"}, method) {
				continue
			}
			o := resolve(all, what, 0).(object)
			id := o["operationId"].(string)
			if slices.Contains(skipped, id) {
				continue
			}
			summary, _ := o["summary"].(string)
			op := Operation{ID: id, Method: strings.ToUpper(method), Path: path, Summary: summary}
			properties, required := object{}, []string{}
			shared, _ := resolve(all, methods["parameters"], 0).([]any)
			own, _ := o["parameters"].([]any)
			body := dig(o, "requestBody", "content", "application/json", "schema")
			for name, schema := range dig(body, "properties") {
				if dig(body, "properties", name)["readOnly"] != true {
					properties[name] = schema
				}
			}
			// All of a PATCH is optional.
			if need, ok := body["required"].([]any); ok && op.Method != "PATCH" {
				for _, name := range need {
					required = append(required, name.(string))
				}
			}
			if body["type"] == "array" {
				op.list, properties["items"], required = true, body, append(required, "items")
			}
			for _, p := range append(shared, own...) {
				p := p.(object)
				name := p["name"].(string)
				schema := object{}
				for key, value := range p["schema"].(object) {
					schema[key] = value
				}
				if text, ok := p["description"]; ok {
					schema["description"] = text
				}
				properties[name] = schema
				if p["in"] == "path" {
					op.path = append(op.path, name)
				} else {
					op.query = append(op.query, name)
				}
				if p["required"] == true {
					required = append(required, name)
				}
			}
			op.Input = object{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
			list = append(list, op)
		}
	}
	slices.SortFunc(list, func(a, b Operation) int { return strings.Compare(a.Path+a.Method, b.Path+b.Method) })
	return list
})

func dig(v any, path ...string) object {
	for _, name := range path {
		o, _ := v.(object)
		v = o[name]
	}
	o, _ := v.(object)
	return o
}

// resolve puts what a $ref names in its place. allOf of objects becomes one object.
func resolve(all object, v any, depth int) any {
	if depth > 40 {
		panic("the contract has a circle")
	}
	switch v := v.(type) {
	case []any:
		list := make([]any, len(v))
		for i := range v {
			list[i] = resolve(all, v[i], depth+1)
		}
		return list
	case object:
		if ref, ok := v["$ref"].(string); ok {
			var at any = all
			for part := range strings.SplitSeq(strings.TrimPrefix(ref, "#/"), "/") {
				at = at.(object)[part]
			}
			return resolve(all, at, depth+1)
		}
		out := object{}
		for key, value := range v {
			out[key] = resolve(all, value, depth+1)
		}
		return out
	}
	return v
}

// Answer is what the API said.
type Answer struct {
	Status int
	Type   string
	Body   []byte
}

// OK says if it worked.
func (a Answer) OK() bool { return a.Status < 300 }

// Do makes a request.
type Do func(*http.Request) (*http.Response, error)

// Call turns the inputs into a request.
func (op Operation) Call(ctx context.Context, do Do, input object) (Answer, error) {
	path, query, body := op.Path, url.Values{}, object{}
	known := dig(op.Input, "properties")
	for name, value := range input {
		if _, ok := known[name]; !ok {
			return Answer{}, fmt.Errorf("%s has no input %q", op.ID, name)
		}
		switch {
		case slices.Contains(op.path, name):
			text := fmt.Sprint(value)
			if text == "" || text == "." || text == ".." {
				return Answer{}, fmt.Errorf("%s is not valid", name)
			}
			path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(text))
		case slices.Contains(op.query, name):
			list, ok := value.([]any)
			if !ok {
				list = []any{value}
			}
			for _, one := range list {
				query.Add(name, fmt.Sprint(one))
			}
		default:
			body[name] = value
		}
	}
	if strings.Contains(path, "{") {
		return Answer{}, fmt.Errorf("%s needs %s", op.ID, strings.Join(op.path, " and "))
	}
	var in io.Reader
	if op.Method != "GET" && op.Method != "DELETE" {
		var what any = body
		if op.list {
			what = body["items"]
		}
		text, err := json.Marshal(what)
		if err != nil {
			return Answer{}, err
		}
		in = bytes.NewReader(text)
	}
	address := "http://jiris" + prefix + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	r, err := http.NewRequestWithContext(ctx, op.Method, address, in)
	if err != nil {
		return Answer{}, err
	}
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	w, err := do(r)
	if err != nil {
		return Answer{}, err
	}
	defer w.Body.Close()
	data, err := io.ReadAll(io.LimitReader(w.Body, 32<<20))
	return Answer{w.StatusCode, w.Header.Get("Content-Type"), data}, err
}
