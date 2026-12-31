package jail

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// run gives what a shell command prints, and if it worked.
func run(t testing.TB, files Files, command string, args ...string) (string, bool) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "nice", append([]string{"-n", "5", "bash", "-c", command, "test"}, args...)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := Start(cmd, files); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	return out.String(), err == nil
}

func TestTheJailIsTight(t *testing.T) {
	if version() == 0 {
		t.Skip("needs Linux 6.12")
	}
	folder := t.TempDir()
	path := func(name string) string {
		file := filepath.Join(folder, name)
		if err := os.WriteFile(file, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	mine, secret, out := path("mine"), path("secret"), path("out")
	files := Files{Read: []string{mine, filepath.Join(folder, "deleted meanwhile")}, Write: []string{out}}
	me := strconv.Itoa(os.Getpid())
	for _, c := range []struct {
		command string
		works   bool
	}{
		{`cat "$1"`, true},
		{`echo new >"$3" && cat "$3"`, true},
		{`echo new >"$1"`, false},
		{`cat "$2"`, false},
		{`echo new >"$2"`, false},
		{`: >"$2"`, false},
		{`rm "$2"`, false},
		{`mv "$3" "$2"`, false},
		{`echo new >"${2%/*}/new"`, false},
		{`ls "${2%/*}"`, false},
		{`chmod 644 "$2"`, false},
		{`cat /etc/passwd`, false},
		{`cat /proc/$4/environ`, false},
		{`kill -0 $4`, false},
		{`kill -0 $$`, true},
		{`renice -n 19 -p $4`, false},
		{`prlimit --pid $4 --cpu=1`, false},
		{`prlimit --cpu=100 true`, true},
		{`taskset -p 1 $4`, false},
		{`python3 -I -c 'import socket; socket.socket(socket.AF_UNIX)'`, false},
		{`python3 -I -c 'import socket; socket.socket(socket.AF_INET, socket.SOCK_DGRAM)'`, false},
		{`python3 -I -c 'import socket; socket.socketpair()'`, true},
	} {
		if text, ok := run(t, files, c.command, mine, secret, out, me); ok != c.works {
			t.Errorf("%s: works %v, want %v: %s", c.command, ok, c.works, text)
		}
	}
	if text, err := os.ReadFile(secret); err != nil || string(text) != "secret" {
		t.Error("the secret changed", string(text), err)
	}
	// The recorder itself keeps its rights, in every thread.
	done := make(chan error)
	for range 100 {
		go func() { _, err := os.ReadFile(secret); done <- err }()
	}
	for range 100 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestAProgramThatIsNotThere(t *testing.T) {
	if err := Start(exec.Command("/usr/bin/there is no such program"), Files{}); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Error(err)
	}
}

func BenchmarkStart(b *testing.B) {
	for name, start := range map[string]func(*exec.Cmd) error{"free": (*exec.Cmd).Start, "jail": func(cmd *exec.Cmd) error { return Start(cmd, Files{}) }} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				cmd := exec.Command("/usr/bin/true")
				if err := start(cmd); err != nil {
					b.Fatal(err)
				}
				if err := cmd.Wait(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
