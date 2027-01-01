package alert

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	mqttclient "github.com/eclipse/paho.mqtt.golang"
	mqttserver "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
)

type house struct {
	*Alerts
	db       *store.Store
	settings model.Settings
	folder   string
	profile  string
}

// build makes a house with one camera, an admin, and somebody who may not see the camera. Both have a phone.
func build(t *testing.T) *house {
	db, err := store.Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	h := &house{db: db, settings: model.NewSettings("House"), folder: t.TempDir()}
	who := access.New(db)
	by := store.Actor{Name: "test"}
	camera := model.NewCamera("door")
	camera.Name = "Front door"
	db.Create(t.Context(), by, "x", store.Cameras, "door", camera)
	for _, u := range []model.User{{ID: "a", Username: "owner", Role: "admin"}, {ID: "b", Username: "kid", Role: "viewer", CameraIDs: []string{"yard"}}} {
		if err := db.Create(t.Context(), by, "x", store.Users, u.ID, u); err != nil {
			t.Fatal(err)
		}
		_, session, err := who.NewToken(t.Context(), u, "phone", u.Role, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetPush(t.Context(), store.Push{TokenID: session.TokenID, Kind: "apns", Address: strings.Repeat(u.ID, 64), Environment: "production"}); err != nil {
			t.Fatal(err)
		}
	}
	h.Alerts = &Alerts{Store: db, Access: who, Settings: func(context.Context) (model.Settings, error) { return h.settings, nil }, Profile: func() string { return h.profile },
		Picture: func(id string) string { return filepath.Join(h.folder, id+".jpg") }}
	h.Init()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; db.Close() })
	return h
}

func (h *house) rule(t *testing.T, change string) {
	t.Helper()
	rule := model.NewAlertRule(store.NewID())
	if err := model.Patch(&rule, []byte(change)); err != nil {
		t.Fatal(err)
	}
	if err := rule.Check(); err != nil {
		t.Fatal(err)
	}
	if err := h.db.Create(t.Context(), store.Actor{Name: "test"}, "x", store.AlertRules, rule.ID, rule); err != nil {
		t.Fatal(err)
	}
}

func person(h *house) model.Event {
	e := model.Event{ID: store.NewID(), CameraID: "door", Label: "person", Score: 0.9, StartedAt: time.Now(), Zones: []string{}}
	os.WriteFile(h.Picture(e.ID), []byte("the picture"), 0o600)
	return e
}

func TestPush(t *testing.T) {
	h := build(t)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	h.settings.Push = &model.PushSettings{KeyID: "ABCDE12345", TeamID: "TEAM567890", Topic: "com.example.jiris", Key: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))}
	if err := h.settings.Check(); err != nil {
		t.Fatal(err)
	}
	type note struct {
		path, topic string
		body        struct {
			Aps struct {
				Alert struct {
					Title string   `json:"title-loc-key"`
					Body  string   `json:"loc-key"`
					Args  []string `json:"loc-args"`
				}
			}
			EventID string `json:"event_id"`
			Picture string
		}
	}
	got := make(chan note, 10)
	var refuse atomic.Bool
	apple := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.Header.Get("authorization"), "bearer "), ".")
		seal, _ := base64.RawURLEncoding.DecodeString(parts[2])
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if len(seal) != 64 || !ecdsa.Verify(&key.PublicKey, sum[:], new(big.Int).SetBytes(seal[:32]), new(big.Int).SetBytes(seal[32:])) {
			t.Error("Apple would refuse the signature")
		}
		var n note
		n.path, n.topic = r.URL.Path, r.Header.Get("apns-topic")
		if err := json.NewDecoder(r.Body).Decode(&n.body); err != nil {
			t.Error(err)
		}
		if refuse.Load() {
			w.WriteHeader(410)
			io.WriteString(w, `{"reason":"Unregistered"}`)
		}
		got <- n
	}))
	defer apple.Close()
	h.APNs = apple.URL
	h.rule(t, `{"name":"People","labels":["person"],"cooldown_seconds":3600,"actions":[{"kind":"push"}]}`)

	e := person(h)
	h.Add("started", e)
	h.Add("updated", e) // the same event does not ring twice
	h.Add("started", person(h))
	n := <-got
	if n.path != "/3/device/"+strings.Repeat("a", 64) || n.topic != "com.example.jiris" || n.body.EventID != e.ID || n.body.Aps.Alert.Title != "push.person.title" || n.body.Aps.Alert.Args[0] != "Front door" {
		t.Fatalf("%+v", n)
	}
	if !strings.HasPrefix(n.body.Picture, "/api/v1/events/"+e.ID+"/thumbnail?access_token=") {
		t.Fatal(n.body.Picture)
	}
	select {
	case n := <-got:
		t.Fatalf("a second one: to somebody who may not see the camera, or during the cooldown: %+v", n)
	case <-time.After(time.Second):
	}

	// Only an admin hears that the disk is broken, unless the rule names somebody else.
	h.rule(t, `{"name":"Health","labels":["disk","camera_offline"],"cooldown_seconds":0,"actions":[{"kind":"push"}]}`)
	h.Problem("disk", "")
	h.Problem("camera_offline", "door")
	titles := map[string]bool{}
	for range 2 {
		n := <-got
		titles[n.body.Aps.Alert.Title] = true
		if n.path != "/3/device/"+strings.Repeat("a", 64) {
			t.Fatalf("%+v", n)
		}
	}
	if !titles["push.disk.title"] || !titles["push.camera_offline.title"] {
		t.Fatal(titles)
	}
	h.rule(t, `{"name":"Kid","labels":["archive"],"cooldown_seconds":0,"actions":[{"kind":"push","user_ids":["b"]}]}`)
	h.Problem("archive", "")
	if n := <-got; n.path != "/3/device/"+strings.Repeat("b", 64) || n.body.Aps.Alert.Title != "push.archive.title" {
		t.Fatalf("%+v", n)
	}
	select {
	case n := <-got:
		t.Fatalf("somebody else heard of it too: %+v", n)
	case <-time.After(300 * time.Millisecond):
	}

	// A label that the app has no words for.
	h.rule(t, `{"name":"Else","labels":["unicorn"],"cooldown_seconds":0,"actions":[{"kind":"push"}]}`)
	odd := person(h)
	odd.Label = "unicorn"
	h.Add("started", odd)
	if n := <-got; n.body.Aps.Alert.Title != "push.other.title" || n.body.Aps.Alert.Body != "push.other.body" {
		t.Fatalf("%+v", n)
	}

	// Apple says that the app was deleted.
	refuse.Store(true)
	h.rule(t, `{"name":"Again","cooldown_seconds":0,"actions":[{"kind":"push"}]}`)
	h.Add("started", person(h))
	<-got
	for i := 0; ; i++ {
		if list, _ := h.db.PushTargets(t.Context()); len(list) == 1 {
			break
		} else if i > 30 {
			t.Fatal("the phone is still in the list", list)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Whatever the detector can find and the recorder can send has words in the app.
func TestTheAppHasTheWords(t *testing.T) {
	var app struct {
		Strings map[string]any
	}
	data, err := os.ReadFile("../../ios/Shared/Localizable.xcstrings")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &app); err != nil {
		t.Fatal(err)
	}
	for _, label := range append([]string{"other"}, inApp...) {
		for _, end := range []string{".title", ".body"} {
			if app.Strings["push."+label+end] == nil {
				t.Errorf("the app has no push.%s%s", label, end)
			}
		}
	}
	models, err := os.ReadFile("../../detector/jiris_detect/models.py")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(models), "\nLABELS = [")
	list, _, _ = strings.Cut(list, "]")
	labels := regexp.MustCompile(`"([a-z]+)"`).FindAllStringSubmatch(list, -1)
	if len(labels) < 10 {
		t.Fatal("cannot read the labels of the detector", labels)
	}
	for _, label := range labels {
		if !slices.Contains(inApp, label[1]) {
			t.Errorf("the detector finds %s, but the app has no word for it", label[1])
		}
	}
}

func TestEmail(t *testing.T) {
	h := build(t)
	listener, _ := net.Listen("tcp", "127.0.0.1:0")
	defer listener.Close()
	mail := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		in := bufio.NewReader(conn)
		io.WriteString(conn, "220 test\r\n")
		var all strings.Builder
		for data := false; ; {
			line, err := in.ReadString('\n')
			if err != nil {
				return
			}
			all.WriteString(line)
			switch {
			case data && line == ".\r\n":
				data = false
				mail <- all.String()
				io.WriteString(conn, "250 ok\r\n")
			case data:
			case strings.HasPrefix(line, "DATA"):
				data = true
				io.WriteString(conn, "354 go\r\n")
			default:
				io.WriteString(conn, "250 ok\r\n")
			}
		}
	}()
	h.settings.Email = &model.EmailSettings{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, From: "box@example.com"}
	h.rule(t, `{"name":"Mail","actions":[{"kind":"email","to":["a@example.com"]}]}`)
	h.Add("started", person(h))
	select {
	case text := <-mail:
		for _, want := range []string{"RCPT TO:<a@example.com>", "=?utf-8?b?" + base64.StdEncoding.EncodeToString([]byte("Person at Front door")), base64.StdEncoding.EncodeToString([]byte("the picture"))} {
			if !strings.Contains(text, want) {
				t.Errorf("no %s in\n%s", want, text)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no mail")
	}
}

func TestMQTT(t *testing.T) {
	h := build(t)
	probe, _ := net.Listen("tcp", "127.0.0.1:0")
	address := probe.Addr().String()
	probe.Close()
	server := mqttserver.New(&mqttserver.Options{Logger: slog.New(slog.DiscardHandler)})
	server.AddHook(new(auth.AllowHook), nil)
	if err := server.AddListener(listeners.NewTCP(listeners.Config{ID: "x", Address: address})); err != nil {
		t.Fatal(err)
	}
	go server.Serve()
	defer server.Close()
	got := make(chan string, 20)
	listen := mqttclient.NewClient(mqttclient.NewClientOptions().AddBroker("tcp://" + address))
	if token := listen.Connect(); token.Wait() && token.Error() != nil {
		t.Fatal(token.Error())
	}
	defer listen.Disconnect(0)
	listen.Subscribe("#", 1, func(_ mqttclient.Client, m mqttclient.Message) { got <- m.Topic() + " " + string(m.Payload()) }).Wait()
	h.settings.MQTT = &model.MQTTSettings{URL: "mqtt://" + address, Prefix: "jiris"}
	if err := h.settings.Check(); err != nil {
		t.Fatal(err)
	}
	h.rule(t, `{"name":"Home","cooldown_seconds":0,"actions":[{"kind":"mqtt","topic":"lights/porch"}]}`)
	h.Add("started", person(h)) // connects
	want := map[string]bool{"jiris/state online": true, "jiris/cameras/door/person ON": true, "lights/porch {": true, "jiris/cameras/door/person OFF": true}
	for deadline := time.After(8 * time.Second); len(want) > 0; {
		select {
		case text := <-got:
			for start := range want {
				if strings.HasPrefix(text, start) {
					delete(want, start)
				}
			}
			if strings.HasPrefix(text, "jiris/state") {
				e := person(h)
				h.Add("started", e)
				h.Add("ended", e)
			}
		case <-deadline:
			t.Fatal("missing: ", want)
		}
	}
}

type countingListener struct {
	net.Listener
	accepts atomic.Int64
	mu      sync.Mutex
	conns   []net.Conn
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.accepts.Add(1)
	l.mu.Lock()
	l.conns = append(l.conns, c)
	l.mu.Unlock()
	return c, nil
}

func (l *countingListener) closeAll() {
	l.mu.Lock()
	list := l.conns
	l.conns = nil
	l.mu.Unlock()
	for _, c := range list {
		_ = c.Close()
	}
}

func makeTestPushSettings(t *testing.T) *model.PushSettings {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return &model.PushSettings{
		KeyID:  "ABCDE12345",
		TeamID: "TEAM567890",
		Topic:  "com.example.jiris",
		Key:    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	}
}

func TestPushPrewarmHTTP2ReuseKeepaliveAndRetry(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cl := &countingListener{Listener: ln}
	var warmCount atomic.Int64
	var idleOnce atomic.Bool
	var expireOnce atomic.Bool
	var lastAuth atomic.Value
	got := make(chan string, 16)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			warmCount.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, `{"reason":"MethodNotAllowed"}`)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Proto != "HTTP/2.0" {
			t.Errorf("expected HTTP/2.0, got %s", r.Proto)
		}
		if idleOnce.CompareAndSwap(true, false) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"reason":"IdleTimeout"}`)
			return
		}
		if expireOnce.CompareAndSwap(true, false) {
			lastAuth.Store(r.Header.Get("authorization"))
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"reason":"ExpiredProviderToken"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		got <- r.URL.Path + "|" + r.Header.Get("authorization")
	}))
	srv.Listener = cl
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	db, err := store.Open(filepath.Join(t.TempDir(), "h2.db"))
	if err != nil {
		t.Fatal(err)
	}
	who := access.New(db)
	by := store.Actor{Name: "test"}
	cam := model.NewCamera("door")
	cam.Name = "Front door"
	if err := db.Create(t.Context(), by, "x", store.Cameras, "door", cam); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		uid := fmt.Sprintf("u%d", i)
		u := model.User{ID: uid, Username: uid, Role: "admin"}
		if err := db.Create(t.Context(), by, "x", store.Users, uid, u); err != nil {
			t.Fatal(err)
		}
		_, sess, err := who.NewToken(t.Context(), u, "phone", "admin", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetPush(t.Context(), store.Push{
			TokenID: sess.TokenID, Kind: "apns", Address: fmt.Sprintf("%064x", i+1), Environment: "production",
		}); err != nil {
			t.Fatal(err)
		}
	}
	rule := model.NewAlertRule("r1")
	rule.Name, rule.CooldownSeconds, rule.Actions = "People", 0, []model.Action{{Kind: "push"}}
	if err := db.Create(t.Context(), by, "x", store.AlertRules, rule.ID, rule); err != nil {
		t.Fatal(err)
	}
	settings := model.NewSettings("House")
	settings.Timezone = "America/Chicago"
	settings.Push = makeTestPushSettings(t)
	folder := t.TempDir()

	a := &Alerts{
		Store:            db,
		Access:           who,
		Settings:         func(context.Context) (model.Settings, error) { return settings, nil },
		Profile:          func() string { return "" },
		Picture:          func(id string) string { return filepath.Join(folder, id+".jpg") },
		APNs:             srv.URL,
		apnsTLS:          &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		apnsPingInterval: 50 * time.Millisecond,
		apnsPingTimeout:  time.Second,
	}
	a.Init()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; db.Close() })

	// 1. Prewarm establishes a single TLS + HTTP/2 connection via GET / and pre-signs the JWT.
	a.Prewarm()
	deadline := time.Now().Add(3 * time.Second)
	for cl.accepts.Load() == 0 || warmCount.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("prewarm did not connect (accepts=%d warm=%d)", cl.accepts.Load(), warmCount.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 2. All 4 family phones multiplex onto the single pre-warmed HTTP/2 connection.
	e := model.Event{ID: store.NewID(), CameraID: "door", Label: "person", Score: 0.95, StartedAt: time.Now().UTC(), Zones: []string{}}
	_ = os.WriteFile(a.Picture(e.ID), []byte("jpg"), 0o600)
	a.Add("started", e)
	seen := map[string]bool{}
	for range 4 {
		select {
		case p := <-got:
			seen[p] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("only received %d/4 pushes", len(seen))
		}
	}
	if cl.accepts.Load() != 1 {
		t.Fatalf("expected 1 reused HTTP/2 connection for prewarm + 4 pushes, got %d", cl.accepts.Load())
	}

	// 3. Idle across multiple HTTP/2 PING intervals: connection stays alive without reconnecting.
	time.Sleep(160 * time.Millisecond)
	a.Add("started", model.Event{ID: store.NewID(), CameraID: "door", Label: "person", Score: 0.95, StartedAt: time.Now().UTC(), Zones: []string{}})
	for range 4 {
		select {
		case <-got:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for push after idle ping window")
		}
	}
	if cl.accepts.Load() != 1 {
		t.Fatalf("expected HTTP/2 PING keepalive to preserve single connection, got %d accepts", cl.accepts.Load())
	}

	// 4. Apple 400 IdleTimeout swaps to a fresh transport and retries transparently.
	idleOnce.Store(true)
	if results, err := a.Test(ctx, rule, "door"); err != nil || len(results) != 1 || !results[0].OK {
		t.Fatalf("IdleTimeout retry failed: results=%+v err=%v", results, err)
	}
	for len(got) > 0 {
		<-got
	}

	// 5. Apple 403 ExpiredProviderToken clears the cached JWT, re-signs, and retries transparently.
	expireOnce.Store(true)
	if results, err := a.Test(ctx, rule, "door"); err != nil || len(results) != 1 || !results[0].OK {
		t.Fatalf("ExpiredProviderToken retry failed: results=%+v err=%v", results, err)
	}
	refreshed := false
	for range 4 {
		select {
		case msg := <-got:
			_, auth, _ := strings.Cut(msg, "|")
			if rejected, ok := lastAuth.Load().(string); ok && rejected != "" && auth != rejected {
				refreshed = true
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for push retry after ExpiredProviderToken")
		}
	}
	if !refreshed {
		t.Fatal("expected ExpiredProviderToken retry to send a newly signed JWT")
	}

	// 6. Proactive refresh threshold (25m) actually signs a new JWT before the 40m hot-path limit.
	a.jwtMu.Lock()
	oldBearer := a.bearer
	a.signed = time.Now().Add(-26 * time.Minute)
	a.jwtMu.Unlock()
	if err := a.warmAPNs(ctx); err != nil {
		t.Fatalf("warmAPNs: %v", err)
	}
	a.jwtMu.RLock()
	newBearer := a.bearer
	a.jwtMu.RUnlock()
	if newBearer == oldBearer {
		t.Fatal("expected proactive refresh at 26m age to sign a fresh JWT")
	}

	// 7. Server forcibly drops a connection that carried real pushes -> immediate automatic re-warm.
	beforeDrop := cl.accepts.Load()
	cl.closeAll()
	deadline = time.Now().Add(3 * time.Second)
	for cl.accepts.Load() <= beforeDrop {
		if time.Now().After(deadline) {
			t.Fatalf("expected automatic re-warm after disconnect, accepts=%d (before=%d)", cl.accepts.Load(), beforeDrop)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type blackholeListener struct {
	net.Listener
	accepts   atomic.Int64
	blackhole atomic.Bool
	mu        sync.Mutex
	conns     []*blackholeConn
}

type blackholeConn struct {
	net.Conn
	hang   *atomic.Bool
	closed chan struct{}
	once   sync.Once
}

func (c *blackholeConn) Read(p []byte) (int, error) {
	if c.hang.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Read(p)
}

func (c *blackholeConn) Write(p []byte) (int, error) {
	if c.hang.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *blackholeConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func (l *blackholeListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	n := l.accepts.Add(1)
	if n == 1 {
		bc := &blackholeConn{Conn: c, hang: &l.blackhole, closed: make(chan struct{})}
		l.mu.Lock()
		l.conns = append(l.conns, bc)
		l.mu.Unlock()
		return bc, nil
	}
	return c, nil
}

func (l *blackholeListener) closeTracked() {
	l.mu.Lock()
	list := l.conns
	l.conns = nil
	l.mu.Unlock()
	for _, c := range list {
		_ = c.Close()
	}
}

// Regression test for silent dead APNs HTTP/2 connection (no TCP RST/FIN): push must fail fast
// on the dead socket, swap to a fresh transport, and deliver promptly without losing the alert.
func TestAPNsSilentDeadConnectionRecoversPromptly(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bl := &blackholeListener{Listener: ln}
	var warmed atomic.Int64
	got := make(chan string, 8)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			warmed.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, `{"reason":"MethodNotAllowed"}`)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		got <- r.URL.Path
	}))
	srv.Listener = bl
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer bl.closeTracked()

	db, err := store.Open(filepath.Join(t.TempDir(), "dead.db"))
	if err != nil {
		t.Fatal(err)
	}
	who := access.New(db)
	by := store.Actor{Name: "test"}
	cam := model.NewCamera("door")
	cam.Name = "Front door"
	_ = db.Create(t.Context(), by, "x", store.Cameras, "door", cam)
	for i := range 2 {
		uid := fmt.Sprintf("u%d", i)
		u := model.User{ID: uid, Username: uid, Role: "admin"}
		_ = db.Create(t.Context(), by, "x", store.Users, uid, u)
		_, sess, _ := who.NewToken(t.Context(), u, "phone", "admin", false)
		_ = db.SetPush(t.Context(), store.Push{
			TokenID: sess.TokenID, Kind: "apns", Address: fmt.Sprintf("%064x", i+1), Environment: "production",
		})
	}
	rule := model.NewAlertRule("r1")
	rule.Name, rule.CooldownSeconds, rule.Actions = "People", 0, []model.Action{{Kind: "push"}}
	_ = db.Create(t.Context(), by, "x", store.AlertRules, rule.ID, rule)
	settings := model.NewSettings("House")
	settings.Push = makeTestPushSettings(t)

	a := &Alerts{
		Store:            db,
		Access:           who,
		Settings:         func(context.Context) (model.Settings, error) { return settings, nil },
		Profile:          func() string { return "" },
		Picture:          func(id string) string { return filepath.Join(t.TempDir(), id+".jpg") },
		APNs:             srv.URL,
		apnsTLS:          &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		apnsPingInterval: 10 * time.Second, // ping won't fire before our assertion; first-attempt timeout must rescue it
		apnsFirstTimeout: 150 * time.Millisecond,
	}
	a.Init()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); bl.closeTracked(); <-done; db.Close() })

	a.Prewarm()
	deadline := time.Now().Add(3 * time.Second)
	for warmed.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("prewarm did not complete")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Let the 405 response finish flushing to the client before blackholing the socket.
	time.Sleep(25 * time.Millisecond)

	// Silently blackhole the already-warm connection (no TCP RST/FIN). New dials still succeed.
	bl.blackhole.Store(true)
	t0 := time.Now()
	results, err := a.Test(ctx, rule, "door")
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	if len(results) != 1 || !results[0].OK {
		t.Fatalf("expected push to recover on fresh connection, got %+v", results)
	}
	for range 2 {
		select {
		case <-got:
		case <-time.After(time.Second):
			t.Fatal("missing push delivery on fresh connection")
		}
	}
	if elapsed := time.Since(t0); elapsed > 1500*time.Millisecond {
		t.Fatalf("recovery took too long: %v", elapsed)
	}
	if accepts := bl.accepts.Load(); accepts < 2 {
		t.Fatalf("expected fresh APNs connection on retry, got accepts=%d", accepts)
	}
}

// Regression test for reconnect storm: when a peer answers warm-up and immediately closes the
// connection, maintainAPNs must apply exponential backoff rather than reconnecting in a tight loop.
func TestAPNsPrematureCloseUsesExponentialBackoff(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cl := &countingListener{Listener: ln}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = io.WriteString(w, `{"reason":"MethodNotAllowed"}`)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		// Forcefully close the underlying connection right after answering warm-up.
		go func() {
			time.Sleep(2 * time.Millisecond)
			cl.closeAll()
		}()
	}))
	srv.Listener = cl
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	db, err := store.Open(filepath.Join(t.TempDir(), "storm.db"))
	if err != nil {
		t.Fatal(err)
	}
	who := access.New(db)
	settings := model.NewSettings("House")
	settings.Push = makeTestPushSettings(t)

	a := &Alerts{
		Store:            db,
		Access:           who,
		Settings:         func(context.Context) (model.Settings, error) { return settings, nil },
		Profile:          func() string { return "" },
		Picture:          func(id string) string { return "" },
		APNs:             srv.URL,
		apnsTLS:          &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		apnsMinBackoff:   70 * time.Millisecond,
		apnsSustainedAge: 60 * time.Second,
	}
	a.Init()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; db.Close() })

	a.Prewarm()
	// With minBackoff=70ms -> delays are 70ms, 140ms, 280ms -> over 350ms expect 2-4 dials, never a storm.
	time.Sleep(350 * time.Millisecond)
	accepts := cl.accepts.Load()
	if accepts < 2 || accepts > 5 {
		t.Fatalf("expected exponential backoff to bound premature reconnects to 2..5 in 350ms, got %d", accepts)
	}
}

// Regression test: when Apple responds slower than the first-attempt timeout (e.g. 4 s vs 3 s)
// and overlapping alerts arrive, retiring a pool must not abort healthy in-flight retries or
// drop any alert.
func TestAPNsSlowServerOverlappingAlertsNeverDrop(t *testing.T) {
	var delivered atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, `{"reason":"MethodNotAllowed"}`)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		// Slower than apnsFirstTimeout (120ms), mirroring 4s Apple response vs 3s first-attempt timeout.
		select {
		case <-time.After(220 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		delivered.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	db, err := store.Open(filepath.Join(t.TempDir(), "slow.db"))
	if err != nil {
		t.Fatal(err)
	}
	who := access.New(db)
	by := store.Actor{Name: "test"}
	cam := model.NewCamera("door")
	cam.Name = "Front door"
	_ = db.Create(t.Context(), by, "x", store.Cameras, "door", cam)
	u := model.User{ID: "u0", Username: "owner", Role: "admin"}
	_ = db.Create(t.Context(), by, "x", store.Users, "u0", u)
	_, sess, _ := who.NewToken(t.Context(), u, "phone", "admin", false)
	_ = db.SetPush(t.Context(), store.Push{
		TokenID: sess.TokenID, Kind: "apns", Address: strings.Repeat("a", 64), Environment: "production",
	})
	rule := model.NewAlertRule("r1")
	rule.Name, rule.CooldownSeconds, rule.Actions = "People", 0, []model.Action{{Kind: "push"}}
	_ = db.Create(t.Context(), by, "x", store.AlertRules, rule.ID, rule)
	settings := model.NewSettings("House")
	settings.Push = makeTestPushSettings(t)

	a := &Alerts{
		Store:            db,
		Access:           who,
		Settings:         func(context.Context) (model.Settings, error) { return settings, nil },
		Profile:          func() string { return "" },
		Picture:          func(id string) string { return filepath.Join(t.TempDir(), id+".jpg") },
		APNs:             srv.URL,
		apnsTLS:          &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		apnsFirstTimeout: 120 * time.Millisecond,
		apnsRetryTimeout: 5 * time.Second,
		apnsRetryStep:    20 * time.Millisecond,
	}
	a.Init()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; db.Close() })

	a.Prewarm()
	time.Sleep(40 * time.Millisecond)

	// Send 3 overlapping alerts staggered across the first-attempt timeout boundary (like 3.2s vs 3s/4s).
	const total = 3
	errs := make([]error, total)
	var wg sync.WaitGroup
	for i := range total {
		if i > 0 {
			time.Sleep(130 * time.Millisecond)
		}
		wg.Go(func() {
			results, err := a.Test(ctx, rule, "door")
			if err != nil {
				errs[i] = err
				return
			}
			if len(results) != 1 || !results[0].OK {
				errs[i] = fmt.Errorf("alert %d failed: %+v", i, results)
			}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("alert %d dropped against slow server: %v", i, err)
		}
	}
	if got := delivered.Load(); got != total {
		t.Fatalf("expected %d delivered alerts, got %d", total, got)
	}
}

type outageListener struct {
	net.Listener
	down    atomic.Bool
	mu      sync.Mutex
	conns   []*outageConn
	accepts atomic.Int64
}

type outageConn struct {
	net.Conn
	down   *atomic.Bool
	closed chan struct{}
	once   sync.Once
}

func (c *outageConn) Read(p []byte) (int, error) {
	if c.down.Load() {
		return 0, net.ErrClosed
	}
	return c.Conn.Read(p)
}

func (c *outageConn) Write(p []byte) (int, error) {
	if c.down.Load() {
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *outageConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func (l *outageListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.accepts.Add(1)
	if l.down.Load() {
		_ = c.Close()
		return &outageConn{Conn: c, down: &l.down, closed: make(chan struct{})}, nil
	}
	oc := &outageConn{Conn: c, down: &l.down, closed: make(chan struct{})}
	l.mu.Lock()
	l.conns = append(l.conns, oc)
	l.mu.Unlock()
	return oc, nil
}

func (l *outageListener) dropOpen() {
	l.mu.Lock()
	list := l.conns
	l.conns = nil
	l.mu.Unlock()
	for _, c := range list {
		_ = c.Close()
	}
}

// Regression test: alerts sent during a multi-retry outage (both overlapping alerts and a
// long single-alert outage) keep retrying until the retry deadline and deliver 0-loss once
// connectivity returns.
func TestAPNsOutageRecoveryDeliversAllAlerts(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ol := &outageListener{Listener: ln}
	var warmed atomic.Int64
	var delivered atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			warmed.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, `{"reason":"MethodNotAllowed"}`)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		delivered.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	srv.Listener = ol
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	defer ol.dropOpen()

	db, err := store.Open(filepath.Join(t.TempDir(), "outage.db"))
	if err != nil {
		t.Fatal(err)
	}
	who := access.New(db)
	by := store.Actor{Name: "test"}
	cam := model.NewCamera("door")
	cam.Name = "Front door"
	_ = db.Create(t.Context(), by, "x", store.Cameras, "door", cam)
	u := model.User{ID: "u0", Username: "owner", Role: "admin"}
	_ = db.Create(t.Context(), by, "x", store.Users, "u0", u)
	_, sess, _ := who.NewToken(t.Context(), u, "phone", "admin", false)
	_ = db.SetPush(t.Context(), store.Push{
		TokenID: sess.TokenID, Kind: "apns", Address: strings.Repeat("a", 64), Environment: "production",
	})
	rule := model.NewAlertRule("r1")
	rule.Name, rule.CooldownSeconds, rule.Actions = "People", 0, []model.Action{{Kind: "push"}}
	_ = db.Create(t.Context(), by, "x", store.AlertRules, rule.ID, rule)
	settings := model.NewSettings("House")
	settings.Push = makeTestPushSettings(t)

	a := &Alerts{
		Store:            db,
		Access:           who,
		Settings:         func(context.Context) (model.Settings, error) { return settings, nil },
		Profile:          func() string { return "" },
		Picture:          func(id string) string { return filepath.Join(t.TempDir(), id+".jpg") },
		APNs:             srv.URL,
		apnsTLS:          &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		apnsFirstTimeout: 120 * time.Millisecond,
		apnsRetryTimeout: 5 * time.Second,
		apnsRetryStep:    30 * time.Millisecond,
		apnsMinBackoff:   50 * time.Millisecond,
	}
	a.Init()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); ol.dropOpen(); <-done; db.Close() })

	a.Prewarm()
	deadline := time.Now().Add(3 * time.Second)
	for warmed.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("prewarm did not complete")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Start a full outage (drop existing socket + reject all new connections for 700ms).
	ol.down.Store(true)
	ol.dropOpen()
	go func() {
		time.Sleep(700 * time.Millisecond)
		ol.down.Store(false)
	}()

	const total = 4
	errs := make([]error, total)
	var wg sync.WaitGroup
	for i := range total {
		if i > 0 {
			time.Sleep(140 * time.Millisecond)
		}
		wg.Go(func() {
			results, err := a.Test(ctx, rule, "door")
			if err != nil {
				errs[i] = err
				return
			}
			if len(results) != 1 || !results[0].OK {
				errs[i] = fmt.Errorf("alert %d failed during outage: %+v", i, results)
			}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("alert %d lost during recoverable outage: %v", i, err)
		}
	}
	if got := delivered.Load(); got != total {
		t.Fatalf("expected %d delivered alerts after outage recovery, got %d", total, got)
	}
}

type activeConnListener struct {
	net.Listener
	accepts atomic.Int64
	active  atomic.Int64
}

type activeTrackedConn struct {
	net.Conn
	active *atomic.Int64
	once   sync.Once
}

func (c *activeTrackedConn) Close() error {
	c.once.Do(func() { c.active.Add(-1) })
	return c.Conn.Close()
}

func (l *activeConnListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.accepts.Add(1)
	l.active.Add(1)
	return &activeTrackedConn{Conn: c, active: &l.active}, nil
}

// Regression test: when slow APNs responses (> first-attempt timeout) rotate pools across
// several alerts, retired pools must be reaped after the retry window so open connections
// return to 1 instead of leaking indefinitely.
func TestAPNsSlowServerReapsRetiredPools(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	al := &activeConnListener{Listener: ln}
	var delivered atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, `{"reason":"MethodNotAllowed"}`)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-time.After(140 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		delivered.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	srv.Listener = al
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	db, err := store.Open(filepath.Join(t.TempDir(), "reap.db"))
	if err != nil {
		t.Fatal(err)
	}
	who := access.New(db)
	by := store.Actor{Name: "test"}
	cam := model.NewCamera("door")
	cam.Name = "Front door"
	_ = db.Create(t.Context(), by, "x", store.Cameras, "door", cam)
	u := model.User{ID: "u0", Username: "owner", Role: "admin"}
	_ = db.Create(t.Context(), by, "x", store.Users, "u0", u)
	_, sess, _ := who.NewToken(t.Context(), u, "phone", "admin", false)
	_ = db.SetPush(t.Context(), store.Push{
		TokenID: sess.TokenID, Kind: "apns", Address: strings.Repeat("a", 64), Environment: "production",
	})
	rule := model.NewAlertRule("r1")
	rule.Name, rule.CooldownSeconds, rule.Actions = "People", 0, []model.Action{{Kind: "push"}}
	_ = db.Create(t.Context(), by, "x", store.AlertRules, rule.ID, rule)
	settings := model.NewSettings("House")
	settings.Push = makeTestPushSettings(t)

	a := &Alerts{
		Store:            db,
		Access:           who,
		Settings:         func(context.Context) (model.Settings, error) { return settings, nil },
		Profile:          func() string { return "" },
		Picture:          func(id string) string { return filepath.Join(t.TempDir(), id+".jpg") },
		APNs:             srv.URL,
		apnsTLS:          &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		apnsFirstTimeout: 80 * time.Millisecond,
		apnsRetryTimeout: 400 * time.Millisecond,
		apnsRetryStep:    15 * time.Millisecond,
	}
	a.Init()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; db.Close() })

	a.Prewarm()
	time.Sleep(30 * time.Millisecond)

	const total = 6
	errs := make([]error, total)
	var wg sync.WaitGroup
	for i := range total {
		if i > 0 {
			time.Sleep(90 * time.Millisecond)
		}
		wg.Go(func() {
			results, err := a.Test(ctx, rule, "door")
			if err != nil {
				errs[i] = err
				return
			}
			if len(results) != 1 || !results[0].OK {
				errs[i] = fmt.Errorf("alert %d failed: %+v", i, results)
			}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("alert %d failed: %v", i, err)
		}
	}
	if got := delivered.Load(); got != total {
		t.Fatalf("expected %d delivered alerts, got %d", total, got)
	}
	if accepts := al.accepts.Load(); accepts < 2 {
		t.Fatalf("expected slow responses to rotate pools (>= 2 accepts), got %d", accepts)
	}

	// Wait past retryWindow (400ms) + 1s reap grace and verify retired pools' connections close back to 1.
	deadline := time.Now().Add(3 * time.Second)
	for al.active.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("retired pools leaked connections: active=%d total_accepts=%d", al.active.Load(), al.accepts.Load())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestPushConcurrentFanoutAndActionIsolation(t *testing.T) {
	h := build(t)
	// Give user "b" access to "door" too so both phones receive pushes for "door".
	err := h.db.Edit(t.Context(), store.Actor{Name: "test"}, "x", store.Users, "b", func(json.RawMessage) (any, error) {
		return model.User{ID: "b", Username: "kid", Role: "viewer"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	h.settings.Push = makeTestPushSettings(t)

	// Barrier proves both phones' APNs requests are in-flight simultaneously (concurrent fan-out).
	var inFlight atomic.Int32
	bothInFlight := make(chan struct{})
	pushDone := make(chan struct{}, 2)
	apple := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inFlight.Add(1) == 2 {
			close(bothInFlight)
		}
		select {
		case <-bothInFlight:
		case <-time.After(2 * time.Second):
			t.Error("second phone did not start concurrently while first phone was in flight")
		}
		w.WriteHeader(http.StatusOK)
		pushDone <- struct{}{}
	}))
	defer apple.Close()
	h.APNs = apple.URL

	// Webhook stays blocked until BOTH push requests finish: proves webhook cannot block push!
	releaseWebhook := make(chan struct{})
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-releaseWebhook:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer hook.Close()

	h.rule(t, fmt.Sprintf(`{"name":"Combo","cooldown_seconds":0,"actions":[{"kind":"webhook","url":%q,"method":"POST"},{"kind":"push"}]}`, hook.URL))
	h.Add("started", person(h))

	for range 2 {
		select {
		case <-pushDone:
		case <-time.After(2 * time.Second):
			close(releaseWebhook)
			t.Fatal("push was blocked by slow webhook or sequential fan-out")
		}
	}
	close(releaseWebhook)
}

func TestMQTTDoesNotBlockPush(t *testing.T) {
	h := build(t)
	h.settings.Push = makeTestPushSettings(t)
	got := make(chan time.Time, 4)
	apple := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		got <- time.Now()
	}))
	defer apple.Close()
	h.APNs = apple.URL
	h.rule(t, `{"name":"People","cooldown_seconds":0,"actions":[{"kind":"push"}]}`)

	// Start with an unreachable MQTT broker, then switch its config so Disconnect(100) runs in the background.
	h.settings.MQTT = &model.MQTTSettings{URL: "mqtt://127.0.0.1:1", Prefix: "jiris1"}
	h.Add("started", person(h))
	<-got

	h.settings.MQTT = &model.MQTTSettings{URL: "mqtt://127.0.0.1:2", Prefix: "jiris2"}
	t0 := time.Now()
	h.Add("started", person(h))
	select {
	case at := <-got:
		if d := at.Sub(t0); d >= 80*time.Millisecond {
			t.Fatalf("push waited %v for MQTT broker disconnect/reconnect", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("push never arrived")
	}
}
