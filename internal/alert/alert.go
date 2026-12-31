// Package alert tells people and other systems about events.
package alert

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"mime/multipart"
	"net"
	"net/http"
	"net/smtp"
	"net/textproto"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// Alerts decides who hears of an event.
type Alerts struct {
	Store    *store.Store
	Access   *access.Access
	Settings func(context.Context) (model.Settings, error)
	Profile  func() string             // the active one
	Picture  func(event string) string // path of the picture of an event

	// For tests. Empty: Apple's servers.
	APNs   string
	Client *http.Client

	queue  chan news
	mutex  sync.Mutex
	last   map[string]time.Time // rule and camera to the last alert
	fired  map[string]time.Time // rule and event
	bearer string
	signed time.Time
	keyOf  string
	broker mqtt.Client
	config string
}

type news struct {
	kind  string
	event model.Event
}

// Run works through the events until ctx ends.
func (a *Alerts) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			a.mutex.Lock()
			if a.broker != nil {
				a.broker.Disconnect(250)
			}
			a.mutex.Unlock()
			return
		case n := <-a.queue:
			a.handle(ctx, n)
		}
	}
}

// Init has to come before Add.
func (a *Alerts) Init() {
	a.queue, a.last, a.fired = make(chan news, 200), map[string]time.Time{}, map[string]time.Time{}
	if a.Client == nil {
		a.Client = &http.Client{Timeout: 20 * time.Second}
	}
}

// Add never waits.
func (a *Alerts) Add(kind string, e model.Event) {
	select {
	case a.queue <- news{kind, e}:
	default:
		slog.Error("too many events, no alert for one", "event", e.ID)
	}
}

// Problem reports something that is wrong with a camera or the box, such as camera_offline.
func (a *Alerts) Problem(label, cameraID string) {
	a.Add("started", model.Event{ID: store.NewID(), CameraID: cameraID, Label: label, StartedAt: time.Now().UTC(), Zones: []string{}})
}

func (a *Alerts) handle(ctx context.Context, n news) {
	settings, err := a.Settings(ctx)
	if err != nil {
		slog.Error("no alerts", "error", err)
		return
	}
	a.publish(settings, n)
	if n.kind == "ended" {
		return
	}
	rules, err := store.List[model.AlertRule](ctx, a.Store, store.AlertRules)
	if err != nil {
		slog.Error("no alerts", "error", err)
		return
	}
	zone, _ := time.LoadLocation(settings.Timezone)
	if zone == nil {
		zone = time.UTC
	}
	now := time.Now()
	for _, rule := range rules {
		if !rule.Fits(n.event, a.Profile(), now.In(zone)) || !a.first(rule, n.event, now) {
			continue
		}
		go func() {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			for _, result := range a.fire(ctx, settings, rule, n.event) {
				if result.Problem != "" {
					slog.Error("an alert did not get out", "rule", rule.Name, "action", result.Action, "problem", result.Problem)
				}
			}
		}()
	}
}

// first says if this rule has to speak: once for each event, and not again during its cooldown.
func (a *Alerts) first(rule model.AlertRule, e model.Event, now time.Time) bool {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	for key, at := range a.fired {
		if now.Sub(at) > time.Hour {
			delete(a.fired, key)
		}
	}
	once, camera := rule.ID+"/"+e.ID, rule.ID+"/"+e.CameraID
	if _, done := a.fired[once]; done || now.Sub(a.last[camera]) < time.Duration(rule.CooldownSeconds)*time.Second {
		return false
	}
	a.fired[once], a.last[camera] = now, now
	return true
}

// Result says what became of one action.
type Result struct {
	Action  string `json:"action"`
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"`
}

// Test fires a rule now, without a real event.
func (a *Alerts) Test(ctx context.Context, rule model.AlertRule, cameraID string) ([]Result, error) {
	settings, err := a.Settings(ctx)
	if err != nil {
		return nil, err
	}
	label := "person"
	if len(rule.Labels) > 0 {
		label = rule.Labels[0]
	}
	return a.fire(ctx, settings, rule, model.Event{ID: store.NewID(), CameraID: cameraID, Label: label, StartedAt: time.Now().UTC(), Zones: []string{}}), nil
}

func (a *Alerts) fire(ctx context.Context, settings model.Settings, rule model.AlertRule, e model.Event) []Result {
	name := settings.Name
	var c model.Camera
	if e.CameraID != "" {
		if err := a.Store.Get(ctx, store.Cameras, e.CameraID, &c); err == nil {
			name = c.Name
		}
	}
	results := []Result{}
	for _, action := range rule.Actions {
		var err error
		switch action.Kind {
		case "push":
			err = a.push(ctx, settings, action, e, name)
		case "email":
			err = a.email(ctx, settings, action, e, name)
		case "webhook":
			err = a.webhook(ctx, action, e, name)
		case "mqtt":
			err = a.mqtt(settings, action, e, name)
		default:
			err = errors.New("not supported")
		}
		r := Result{Action: action.Kind, OK: err == nil}
		if err != nil {
			r.Problem = err.Error()
		}
		results = append(results, r)
	}
	return results
}

// --- push

const (
	appleLive = "https://api.push.apple.com"
	appleTest = "https://api.sandbox.push.apple.com"
)

func (a *Alerts) push(ctx context.Context, settings model.Settings, action model.Action, e model.Event, camera string) error {
	if settings.Push == nil || settings.Push.Key == "" {
		return errors.New("push is not set up: settings.push needs the key of Apple")
	}
	bearer, err := a.apple(settings.Push)
	if err != nil {
		return err
	}
	targets, err := a.Store.PushTargets(ctx)
	if err != nil {
		return err
	}
	words := e.Label
	if !slices.Contains(inApp, words) {
		words = "other"
	}
	var problems []error
	sent := 0
	for _, target := range targets {
		if action.UserIDs != nil && !slices.Contains(action.UserIDs, target.UserID) {
			continue
		}
		session, err := a.Access.ByID(ctx, target.TokenID)
		if err != nil || e.CameraID != "" && !session.Sees(e.CameraID) {
			continue
		}
		// Who can repair it hears of a problem, and the family does not, unless the rule names them.
		if action.UserIDs == nil && slices.Contains(Problems, e.Label) && !session.Can("admin") {
			continue
		}
		message := map[string]any{"aps": map[string]any{
			"alert": map[string]any{"title-loc-key": "push." + words + ".title", "loc-key": "push." + words + ".body", "loc-args": []string{camera}},
			"sound": "default", "thread-id": e.CameraID, "category": "EVENT", "mutable-content": 1, "interruption-level": "time-sensitive"},
			"event_id": e.ID, "camera_id": e.CameraID}
		if _, err := os.Stat(a.Picture(e.ID)); err == nil && (action.Picture == nil || *action.Picture) {
			// The phone fetches it from the box. Apple sees neither the picture nor a token that opens more than it.
			if media, err := a.Access.PictureToken(ctx, session, e.ID); err == nil {
				message["picture"] = "/api/v1/events/" + e.ID + "/thumbnail?access_token=" + media
			}
		}
		if err := a.apns(ctx, settings.Push.Topic, bearer, target, e.ID, message); err != nil {
			problems = append(problems, err)
			continue
		}
		sent++
	}
	if sent == 0 && len(problems) == 0 {
		return errors.New("no phone has notifications turned on")
	}
	return errors.Join(problems...)
}

func (a *Alerts) apns(ctx context.Context, topic, bearer string, target store.Push, id string, message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	host := appleLive
	if target.Environment == "development" {
		host = appleTest
	}
	if a.APNs != "" {
		host = a.APNs
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/3/device/"+target.Address, bytes.NewReader(data))
	if err != nil {
		return err
	}
	for key, value := range map[string]string{"authorization": "bearer " + bearer, "apns-topic": topic, "apns-push-type": "alert", "apns-priority": "10",
		"apns-expiration": fmt.Sprint(time.Now().Add(time.Hour).Unix()), "apns-collapse-id": id} {
		r.Header.Set(key, value)
	}
	w, err := a.Client.Do(r)
	if err != nil {
		return fmt.Errorf("cannot reach Apple: %w", err)
	}
	defer w.Body.Close()
	if w.StatusCode == http.StatusOK {
		return nil
	}
	var why struct{ Reason string }
	json.NewDecoder(io.LimitReader(w.Body, 10_000)).Decode(&why)
	if w.StatusCode == http.StatusGone || why.Reason == "BadDeviceToken" || why.Reason == "Unregistered" { // the app was deleted
		a.Store.DeletePush(ctx, target.TokenID)
	}
	return fmt.Errorf("apple refused: %d %s", w.StatusCode, why.Reason)
}

// apple signs the login for Apple's servers. Apple wants a new one at least each hour, but not often.
func (a *Alerts) apple(p *model.PushSettings) (string, error) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if id := p.KeyID + p.TeamID + p.Key; a.keyOf == id && time.Since(a.signed) < 40*time.Minute {
		return a.bearer, nil
	}
	key, err := AppleKey(p.Key)
	if err != nil {
		return "", err
	}
	part := func(v any) string {
		data, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	text := part(map[string]string{"alg": "ES256", "kid": p.KeyID}) + "." + part(map[string]any{"iss": p.TeamID, "iat": time.Now().Unix()})
	sum := sha256.Sum256([]byte(text))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	seal := make([]byte, 64)
	pad := func(n *big.Int, to []byte) { n.FillBytes(to) }
	pad(r, seal[:32])
	pad(s, seal[32:])
	a.bearer, a.signed, a.keyOf = text+"."+base64.RawURLEncoding.EncodeToString(seal), time.Now(), p.KeyID+p.TeamID+p.Key
	return a.bearer, nil
}

// AppleKey reads the text of a .p8 file.
func AppleKey(text string) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("this is not the content of a .p8 file")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("this is not the content of a .p8 file")
	}
	private, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("this is not a key for push notifications")
	}
	return private, nil
}

// --- webhook, email, MQTT

type report struct {
	model.Event
	Camera string `json:"camera"`
}

func (a *Alerts) webhook(ctx context.Context, action model.Action, e model.Event, camera string) error {
	var in io.Reader
	if action.Method == "POST" {
		data, err := json.Marshal(report{e, camera})
		if err != nil {
			return err
		}
		in = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(ctx, action.Method, action.URL, in)
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "JIris")
	w, err := a.Client.Do(r)
	if err != nil {
		return err
	}
	w.Body.Close()
	if w.StatusCode >= 300 {
		return fmt.Errorf("the other side answered %s", w.Status)
	}
	return nil
}

func subject(e model.Event, camera string) string {
	text := ""
	if form, ok := subjects[e.Label]; ok {
		text = fmt.Sprintf(form, camera)
	} else {
		text = fmt.Sprintf(otherSubject, camera, strings.ToUpper(e.Label[:1])+e.Label[1:])
	}
	return strings.Map(func(r rune) rune { // a name must not add lines to the head of the email
		if r < ' ' {
			return ' '
		}
		return r
	}, text)
}

func (a *Alerts) email(ctx context.Context, settings model.Settings, action model.Action, e model.Event, camera string) error {
	s := settings.Email
	if s == nil {
		return errors.New("email is not set up")
	}
	zone, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		zone = time.UTC
	}
	title := subject(e, camera)
	var out bytes.Buffer
	parts := multipart.NewWriter(&out)
	fmt.Fprintf(&out, "From: %s\r\nTo: %s\r\nSubject: =?utf-8?b?%s?=\r\nDate: %s\r\nMessage-ID: <%s@jiris>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=%s\r\n\r\n",
		s.From, strings.Join(action.To, ", "), base64.StdEncoding.EncodeToString([]byte(title)), time.Now().Format(time.RFC1123Z), store.NewID(), parts.Boundary())
	text, _ := parts.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/plain; charset=utf-8"}})
	fmt.Fprintf(text, body, title, e.StartedAt.In(zone).Format("2006-01-02 15:04:05"))
	if picture, err := os.ReadFile(a.Picture(e.ID)); err == nil && (action.Picture == nil || *action.Picture) {
		file, _ := parts.CreatePart(textproto.MIMEHeader{"Content-Type": {"image/jpeg"}, "Content-Transfer-Encoding": {"base64"}, "Content-Disposition": {`attachment; filename="event.jpg"`}})
		code := base64.StdEncoding.EncodeToString(picture)
		for len(code) > 76 {
			io.WriteString(file, code[:76]+"\r\n")
			code = code[76:]
		}
		io.WriteString(file, code)
	}
	parts.Close()
	return send(ctx, s, action.To, out.Bytes())
}

func send(ctx context.Context, s *model.EmailSettings, to []string, message []byte) error {
	address := net.JoinHostPort(s.Host, fmt.Sprint(s.Port))
	conn, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(45 * time.Second))
	config := &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	if s.Port == 465 {
		conn = tls.Client(conn, config)
	}
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok && s.Port != 465 {
		if err := c.StartTLS(config); err != nil {
			return err
		}
	}
	if s.Username != "" { // PlainAuth refuses to send a password without encryption
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(s.From); err != nil {
		return err
	}
	for _, one := range to {
		if err := c.Rcpt(one); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(message); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// connection gives the client for the broker of the settings, or nil. It reconnects by itself.
func (a *Alerts) connection(s *model.MQTTSettings) mqtt.Client {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	config, _ := json.Marshal(s)
	if a.config == string(config) {
		return a.broker
	}
	if a.broker != nil {
		a.broker.Disconnect(100)
	}
	a.broker, a.config = nil, string(config)
	if s == nil {
		return nil
	}
	state := s.Prefix + "/state"
	options := mqtt.NewClientOptions().AddBroker(s.URL).SetClientID("jiris-"+store.NewID()[:6]).SetUsername(s.Username).SetPassword(s.Password).
		SetConnectRetry(true).SetConnectRetryInterval(15*time.Second).SetConnectTimeout(10*time.Second).SetWriteTimeout(10*time.Second).
		SetWill(state, "offline", 1, true).SetOnConnectHandler(func(c mqtt.Client) { c.Publish(state, 1, true, "online") })
	a.broker = mqtt.NewClient(options)
	a.broker.Connect()
	return a.broker
}

// publish sends every event to the broker, so that a home automation needs no rule here.
func (a *Alerts) publish(settings model.Settings, n news) {
	broker := a.connection(settings.MQTT)
	if broker == nil || !broker.IsConnectionOpen() {
		return
	}
	data, _ := json.Marshal(map[string]any{"kind": n.kind, "event": n.event})
	broker.Publish(settings.MQTT.Prefix+"/events", 0, false, data)
	if n.event.CameraID != "" && n.kind != "updated" {
		state := map[string]string{"started": "ON", "ended": "OFF"}[n.kind]
		broker.Publish(settings.MQTT.Prefix+"/cameras/"+n.event.CameraID+"/"+n.event.Label, 0, false, state)
	}
}

func (a *Alerts) mqtt(settings model.Settings, action model.Action, e model.Event, camera string) error {
	broker := a.connection(settings.MQTT)
	if broker == nil {
		return errors.New("MQTT is not set up")
	}
	topic := action.Topic
	if topic == "" {
		topic = settings.MQTT.Prefix + "/alerts"
	}
	data, _ := json.Marshal(report{e, camera})
	token := broker.Publish(topic, 1, false, data)
	if !token.WaitTimeout(10 * time.Second) {
		return errors.New("the MQTT broker does not answer")
	}
	return token.Error()
}
