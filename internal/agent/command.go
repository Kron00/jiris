package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
)

const usage = `jiris: the whole API of this box, for agents and scripts.

  jiris                                      all operations
  jiris help updateCamera                    the inputs of one
  jiris listCameras
  jiris updateCamera id=door record.mode=events motion.sensitivity=60
  jiris updateCamera id=door --json change.json    - reads it from stdin
  jiris getSnapshot id=door > door.jpg

A value is JSON when it can be, otherwise text. On the box it needs sudo and no token.
From somewhere else set JIRIS_URL, such as http://box:8480, and JIRIS_TOKEN.
`

// Socket is where the recorder answers without a token. Only root and the recorder can open it.
const Socket = "/run/jiris/local.sock"

// Command is the program jiris. It returns the exit code.
func Command(ctx context.Context, args []string, in io.Reader, out, problems io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" && len(args) == 1 {
		fmt.Fprintf(out, "%s\n", usage)
		for _, op := range Operations() {
			fmt.Fprintf(out, "%-26s %s\n", op.ID, op.Summary)
		}
		return 0
	}
	name := args[0]
	if name == "help" {
		name = args[1]
	}
	i := slices.IndexFunc(Operations(), func(op Operation) bool { return op.ID == name })
	if i < 0 {
		fmt.Fprintf(problems, "jiris: there is no operation %s. Run jiris to see all.\n", name)
		return 2
	}
	op := Operations()[i]
	if args[0] == "help" {
		text, _ := json.MarshalIndent(op.Input, "", "  ")
		fmt.Fprintf(out, "%s %s\n%s\n%s\n", op.Method, op.Path, op.Summary, text)
		return 0
	}
	input, err := inputs(args[1:], in)
	if err != nil {
		fmt.Fprintln(problems, "jiris:", err)
		return 2
	}
	answer, err := op.Call(ctx, remote(), input)
	if err != nil {
		fmt.Fprintln(problems, "jiris:", err)
		return 1
	}
	if !answer.OK() {
		fmt.Fprintf(problems, "jiris: %d %s\n", answer.Status, bytes.TrimSpace(answer.Body))
		return 1
	}
	if strings.HasPrefix(answer.Type, "application/json") {
		var pretty bytes.Buffer
		if json.Indent(&pretty, bytes.TrimSpace(answer.Body), "", "  ") == nil {
			answer.Body = append(pretty.Bytes(), '\n')
		}
	}
	out.Write(answer.Body)
	return 0
}

// inputs reads a.b=c and --json.
func inputs(args []string, in io.Reader) (object, error) {
	input := object{}
	for i := 0; i < len(args); i++ {
		if args[i] == "--json" {
			i++
			if i == len(args) {
				return nil, errors.New("--json needs a file, or - for stdin")
			}
			text, err := []byte(nil), error(nil)
			if args[i] == "-" {
				text, err = io.ReadAll(in)
			} else {
				text, err = os.ReadFile(args[i])
			}
			if err != nil {
				return nil, err
			}
			var more object
			if err := json.Unmarshal(text, &more); err != nil {
				return nil, fmt.Errorf("%s: %w", args[i], err)
			}
			for key, value := range more {
				input[key] = value
			}
			continue
		}
		name, text, ok := strings.Cut(args[i], "=")
		if !ok {
			return nil, fmt.Errorf("%q is not name=value", args[i])
		}
		var value any
		if json.Unmarshal([]byte(text), &value) != nil {
			value = text
		}
		at, parts := input, strings.Split(name, ".")
		for _, part := range parts[:len(parts)-1] {
			inner, ok := at[part].(object)
			if !ok {
				inner = object{}
				at[part] = inner
			}
			at = inner
		}
		at[parts[len(parts)-1]] = value
	}
	return input, nil
}

func remote() Do {
	client := &http.Client{}
	address, token := os.Getenv("JIRIS_URL"), os.Getenv("JIRIS_TOKEN")
	if address == "" {
		path := cmp.Or(os.Getenv("JIRIS_LOCAL_SOCKET"), Socket)
		client.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
			if errors.Is(err, os.ErrPermission) {
				err = errors.New("use sudo")
			}
			return c, err
		}}
	}
	return func(r *http.Request) (*http.Response, error) {
		if address != "" {
			base, err := url.Parse(address)
			if err != nil {
				return nil, err
			}
			r.URL.Scheme, r.URL.Host, r.Host = base.Scheme, base.Host, base.Host
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return client.Do(r)
	}
}
