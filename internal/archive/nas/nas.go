// Package nas is a file server for tests: Samba, without root, for as long as the test runs.
package nas

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Username is the account that runs the test: without root, Samba has no other.
var Username = func() string { u, _ := user.Current(); return u.Username }()

// Password of the test server.
const Password = "p@ss word"

// Server is one share, "cameras".
type Server struct {
	URL    string // without the share
	Folder string // cameras is in it

	t      *testing.T
	config string
	port   string
	smbd   *exec.Cmd
}

// Start starts Samba, or skips the test on a computer without it.
func Start(t *testing.T) *Server {
	t.Helper()
	program := find(t, "smbd")
	dir, err := os.MkdirTemp("", "nas") // the names of its sockets must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := &Server{t: t, Folder: filepath.Join(dir, "disk"), config: filepath.Join(dir, "smb.conf")}
	if err := os.MkdirAll(filepath.Join(s.Folder, "cameras"), 0o755); err != nil {
		t.Fatal(err)
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, s.port, _ = net.SplitHostPort(free.Addr().String())
	free.Close()
	s.URL = "smb://127.0.0.1:" + s.port
	config := fmt.Sprintf(`[global]
smb ports = %s
interfaces = 127.0.0.1
bind interfaces only = yes
disable netbios = yes
disable spoolss = yes
load printers = no
server role = standalone server
server signing = mandatory
map to guest = never
passdb backend = tdbsam
log level = 1
log file = %[2]s/log
private dir = %[2]s
lock directory = %[2]s
state directory = %[2]s
cache directory = %[2]s
pid directory = %[2]s
ncalrpc dir = %[2]s/rpc
[cameras]
path = %[3]s/cameras
read only = no
`, s.port, dir, s.Folder)
	if err := os.WriteFile(s.config, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	add := exec.Command(find(t, "pdbedit"), "-s", s.config, "-a", "-t", "-u", Username)
	add.Stdin = strings.NewReader(Password + "\n" + Password + "\n")
	if text, err := add.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, text)
	}
	s.smbd = exec.Command(program)
	s.Run()
	t.Cleanup(s.Stop)
	return s
}

func find(t *testing.T, name string) string {
	t.Helper()
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	if _, err := os.Stat("/usr/sbin/" + name); err == nil {
		return "/usr/sbin/" + name
	}
	t.Skip("no Samba here: apt-get install samba")
	return ""
}

// Run starts it again after Stop.
func (s *Server) Run() {
	s.t.Helper()
	s.smbd = exec.Command(s.smbd.Path, "--foreground", "--no-process-group", "-s", s.config)
	s.smbd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := s.smbd.Start(); err != nil {
		s.t.Fatal(err)
	}
	for range 100 {
		if conn, err := net.Dial("tcp", "127.0.0.1:"+s.port); err == nil {
			conn.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	text, _ := os.ReadFile(filepath.Join(filepath.Dir(s.config), "log"))
	s.t.Fatalf("Samba does not start: %s", text)
}

// Stop is a NAS that goes off, with all its connections.
func (s *Server) Stop() {
	if s.smbd.Process != nil {
		syscall.Kill(-s.smbd.Process.Pid, syscall.SIGKILL)
		s.smbd.Wait()
		s.smbd.Process = nil
	}
}
