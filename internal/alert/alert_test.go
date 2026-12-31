package alert

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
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
