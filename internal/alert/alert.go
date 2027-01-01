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
	"mime/multipart"
	"net"
	"net/http"
	"net/smtp"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	Now    func() time.Time

	// Test hooks for tuning APNs TLS/HTTP2 behavior without replacing the persistent transport.
	apnsTLS          *tls.Config
	apnsPingInterval time.Duration
	apnsPingTimeout  time.Duration
	apnsFirstTimeout time.Duration
	apnsRetryTimeout time.Duration
	apnsRetryStep    time.Duration
	apnsSustainedAge time.Duration
	apnsMinBackoff   time.Duration

	queue chan news

	// Cooldown / deduplication state.
	mutex     sync.Mutex
	last      map[string]time.Time // rule and camera to the last alert
	fired     map[string]time.Time // rule and event
	pushed    map[string]time.Time // user and event (decided once per user/event)
	lastPrune time.Time

	// In-memory presence LAN-proof challenge and burst backoff state.
	presence *PresenceTracker
	backoff  *Backoff

	// Cached *time.Location by IANA timezone name.
	tzMu    sync.RWMutex
	tzCache map[string]*time.Location

	// APNs ES256 JWT bearer token & parsed private key cache.
	jwtMu      sync.RWMutex
	bearer     string
	signed     time.Time
	keyID      string
	teamID     string
	keyPEM     string
	signingKey *ecdsa.PrivateKey

	// Dedicated persistent HTTP/2 APNs pool and reconnect management.
	customClient     bool
	apnsMu           sync.RWMutex
	pool             *apnsPool
	retiredPools     []*apnsPool
	warmMu           sync.Mutex
	pendingClose     bool
	pendingSustained bool
	warmSignal       chan struct{}
	warmImmediate    chan struct{}
	pushOK           chan struct{}
	apnsActive       atomic.Bool

	// Asynchronous MQTT publisher so a slow or reconnecting broker never delays push.
	mqttQueue  chan mqttJob
	mqttMu     sync.Mutex
	broker     mqtt.Client
	config     string
	mqttActive atomic.Bool
}

type news struct {
	kind  string
	event model.Event
}

type mqttJob struct {
	settings *model.MQTTSettings
	news     news
}

type apnsPool struct {
	alerts    *Alerts
	transport *http.Transport
	client    *http.Client
	pushSeq   atomic.Int64

	mu        sync.Mutex
	retired   bool
	closed    bool
	reapTimer *time.Timer
	conns     map[*trackedConn]struct{}
	byAddr    map[string]int
}

type trackedConn struct {
	net.Conn
	pool     *apnsPool
	addr     string
	openedAt time.Time
	dialSeq  int64
	once     sync.Once
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { c.pool.onConnClosed(c) })
	return err
}

func (p *apnsPool) track(addr string, conn net.Conn) (net.Conn, error) {
	tc := &trackedConn{
		Conn:     conn,
		pool:     p,
		addr:     addr,
		openedAt: time.Now(),
		dialSeq:  p.pushSeq.Load(),
	}
	p.mu.Lock()
	if p.retired {
		p.mu.Unlock()
		_ = conn.Close()
		return nil, net.ErrClosed
	}
	p.conns[tc] = struct{}{}
	p.byAddr[addr]++
	p.mu.Unlock()
	return tc, nil
}

func (p *apnsPool) onConnClosed(tc *trackedConn) {
	p.mu.Lock()
	delete(p.conns, tc)
	if p.byAddr[tc.addr] > 0 {
		p.byAddr[tc.addr]--
	}
	remaining := p.byAddr[tc.addr]
	retired := p.retired
	p.mu.Unlock()
	if !retired && remaining == 0 {
		hadPush := p.pushSeq.Load() > tc.dialSeq
		p.alerts.onAPNsConnClosed(time.Since(tc.openedAt), hadPush)
	}
}

func (p *apnsPool) isRetired() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.retired
}

func (p *apnsPool) hasOpenConn(addr string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.retired && p.byAddr[addr] > 0
}

func (p *apnsPool) hasAnyOpenConn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.conns) > 0
}

// retire stops idle connection reuse on p without forcibly aborting healthy in-flight
// streams, then reaps any remaining connections once reapAfter elapses so retired pools
// do not leak idle HTTP/2 sockets forever.
func (p *apnsPool) retire(reapAfter time.Duration) {
	p.mu.Lock()
	if p.retired {
		p.mu.Unlock()
		return
	}
	p.retired = true
	if reapAfter > 0 {
		p.reapTimer = time.AfterFunc(reapAfter, p.retireAndClose)
	}
	p.mu.Unlock()
	p.transport.CloseIdleConnections()
}

func (p *apnsPool) retireAndClose() {
	p.mu.Lock()
	p.retired = true
	if p.reapTimer != nil {
		p.reapTimer.Stop()
		p.reapTimer = nil
	}
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	open := make([]*trackedConn, 0, len(p.conns))
	for tc := range p.conns {
		open = append(open, tc)
	}
	p.mu.Unlock()
	for _, tc := range open {
		_ = tc.Close()
	}
	p.transport.CloseIdleConnections()
}

// Run works through the events until ctx ends.
func (a *Alerts) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { a.runMQTT(ctx) })
	wg.Go(func() { a.maintainAPNs(ctx) })
	defer func() {
		wg.Wait()
		a.apnsMu.Lock()
		p := a.pool
		a.pool = nil
		retired := a.retiredPools
		a.retiredPools = nil
		a.apnsMu.Unlock()
		if p != nil {
			p.retireAndClose()
		}
		for _, old := range retired {
			old.retireAndClose()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case n := <-a.queue:
			a.handle(ctx, n)
		}
	}
}

// Init has to come before Add.
func (a *Alerts) Init() {
	a.queue = make(chan news, 200)
	a.last = map[string]time.Time{}
	a.fired = map[string]time.Time{}
	a.pushed = map[string]time.Time{}
	a.presence = NewPresenceTracker()
	a.backoff = NewBackoff()
	a.tzCache = map[string]*time.Location{}
	a.warmSignal = make(chan struct{}, 1)
	a.warmImmediate = make(chan struct{}, 1)
	a.pushOK = make(chan struct{}, 1)
	a.mqttQueue = make(chan mqttJob, 256)

	if a.Client != nil {
		// Caller injected a custom HTTP client (e.g. unit tests); honor it for APNs as well.
		a.customClient = true
		return
	}
	a.Client = &http.Client{Timeout: 20 * time.Second}
	a.pool = a.newAPNsPool()
}

func (a *Alerts) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Alerts) presenceTracker() *PresenceTracker {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if a.presence == nil {
		a.presence = NewPresenceTracker()
	}
	return a.presence
}

func (a *Alerts) backoffTracker() *Backoff {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if a.backoff == nil {
		a.backoff = NewBackoff()
	}
	return a.backoff
}

// IsPresenceTrusted says whether a user's presence row is currently a trusted home claim.
func (a *Alerts) IsPresenceTrusted(p store.Presence, now time.Time) bool {
	return a.presenceTracker().IsTrustedHome(p, now)
}

// OnPresenceUpdate updates LAN-proof challenge state and resets burst backoff when a user's presence state changes.
func (a *Alerts) OnPresenceUpdate(userID, tokenID, prevState, newState, source string, now time.Time) {
	a.presenceTracker().OnPresenceUpdate(userID, tokenID, prevState, newState, source, now)
	if prevState != newState {
		a.backoffTracker().ResetUser(userID)
	}
}

// OnPresenceDelete clears challenge state and resets burst backoff when a phone leaves presence.
func (a *Alerts) OnPresenceDelete(userID string) {
	a.presenceTracker().OnPresenceDelete(userID)
	a.backoffTracker().ResetUser(userID)
}

// OnUserDeleted clears all in-memory notification state for a deleted user.
func (a *Alerts) OnUserDeleted(userID string) {
	a.presenceTracker().OnPresenceDelete(userID)
	a.backoffTracker().ResetUser(userID)
}

func (a *Alerts) firstAttemptTimeout() time.Duration {
	if a.apnsFirstTimeout > 0 {
		return a.apnsFirstTimeout
	}
	return 3 * time.Second
}

func (a *Alerts) retryWindow() time.Duration {
	if a.apnsRetryTimeout > 0 {
		return a.apnsRetryTimeout
	}
	return 40 * time.Second
}

func (a *Alerts) retryStep() time.Duration {
	if a.apnsRetryStep > 0 {
		return a.apnsRetryStep
	}
	return 100 * time.Millisecond
}

func (a *Alerts) sustainedConnAge() time.Duration {
	if a.apnsSustainedAge > 0 {
		return a.apnsSustainedAge
	}
	return 60 * time.Second
}

func (a *Alerts) minWarmBackoff() time.Duration {
	if a.apnsMinBackoff > 0 {
		return a.apnsMinBackoff
	}
	return 2 * time.Second
}

func (a *Alerts) newAPNsPool() *apnsPool {
	pingInterval := a.apnsPingInterval
	if pingInterval == 0 {
		pingInterval = 15 * time.Second
	}
	pingTimeout := a.apnsPingTimeout
	if pingTimeout == 0 {
		pingTimeout = 5 * time.Second
	}
	var tlsConfig *tls.Config
	if a.apnsTLS != nil {
		tlsConfig = a.apnsTLS.Clone()
	} else {
		tlsConfig = &tls.Config{}
	}
	if tlsConfig.MinVersion == 0 {
		tlsConfig.MinVersion = tls.VersionTLS12
	}
	if tlsConfig.ClientSessionCache == nil {
		tlsConfig.ClientSessionCache = tls.NewLRUClientSessionCache(16)
	}
	p := &apnsPool{
		alerts: a,
		conns:  map[*trackedConn]struct{}{},
		byAddr: map[string]int{},
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	p.transport = &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return p.track(addr, conn)
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       0, // Keep APNs HTTP/2 connections open; HTTP/2 PING detects dead links.
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig:       tlsConfig,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout:  pingInterval,
			PingTimeout:      pingTimeout,
			WriteByteTimeout: 10 * time.Second,
		},
	}
	p.client = &http.Client{Timeout: 15 * time.Second, Transport: p.transport}
	return p
}

func (a *Alerts) currentAPNsClient() (*apnsPool, *http.Client) {
	if a.customClient {
		return nil, a.Client
	}
	a.apnsMu.RLock()
	p := a.pool
	a.apnsMu.RUnlock()
	if p != nil {
		return p, p.client
	}
	return nil, a.Client
}

// replaceAPNsPool swaps out a stale/broken pool for a fresh HTTP/2 transport once across
// concurrent push goroutines. It retires idle connections on the old pool without killing
// healthy in-flight retries that may still be waiting on a slow APNs response.
func (a *Alerts) replaceAPNsPool(failed *apnsPool) *apnsPool {
	a.apnsMu.Lock()
	if a.pool == nil {
		a.apnsMu.Unlock()
		return nil
	}
	if a.pool != failed {
		fresh := a.pool
		a.apnsMu.Unlock()
		return fresh
	}
	fresh := a.newAPNsPool()
	a.pool = fresh
	// Prune already-drained retired pools so shutdown only needs to close live leftovers.
	kept := a.retiredPools[:0]
	for _, old := range a.retiredPools {
		if old.hasAnyOpenConn() {
			kept = append(kept, old)
		}
	}
	a.retiredPools = append(kept, failed)
	a.apnsMu.Unlock()
	failed.retire(a.retryWindow() + time.Second)
	return fresh
}

// scheduleWarmRetry asks maintainAPNs to schedule a backed-off background warm-up when a
// fresh-pool push fails (e.g. during a transient WAN outage), so the next alert after the
// outage recovers hits a warm connection.
func (a *Alerts) scheduleWarmRetry() {
	a.apnsActive.Store(true)
	a.onAPNsConnClosed(0, false)
}

func (a *Alerts) onAPNsConnClosed(lifetime time.Duration, hadPush bool) {
	if !a.apnsActive.Load() || a.warmSignal == nil {
		return
	}
	sustained := hadPush || lifetime >= a.sustainedConnAge()
	a.warmMu.Lock()
	if !a.pendingClose {
		a.pendingClose = true
		a.pendingSustained = sustained
	} else if !sustained {
		// Never let a premature close be masked by an earlier sustained close.
		a.pendingSustained = false
	}
	a.warmMu.Unlock()
	select {
	case a.warmSignal <- struct{}{}:
	default:
	}
}

func (a *Alerts) takeCloseEvent() (closed, sustained bool) {
	a.warmMu.Lock()
	closed, sustained = a.pendingClose, a.pendingSustained
	a.pendingClose, a.pendingSustained = false, false
	a.warmMu.Unlock()
	return closed, sustained
}

// Prewarm triggers proactive APNs JWT signing and HTTP/2 connection pre-warming in the background.
// Safe to call at startup and whenever settings change.
func (a *Alerts) Prewarm() {
	a.apnsActive.Store(true)
	if a.warmImmediate == nil {
		return
	}
	select {
	case a.warmImmediate <- struct{}{}:
	default:
	}
}

func (a *Alerts) noteAPNsSuccess() {
	a.apnsActive.Store(true)
	if a.pushOK == nil {
		return
	}
	select {
	case a.pushOK <- struct{}{}:
	default:
	}
}

// maintainAPNs keeps the APNs JWT bearer token fresh and pre-warms persistent HTTP/2 connections
// when Push is configured, applying exponential backoff on failures or premature peer closes.
func (a *Alerts) maintainAPNs(ctx context.Context) {
	const (
		refreshInterval = 30 * time.Minute
		maxBackoff      = 5 * time.Minute
	)
	minBackoff := a.minWarmBackoff()
	ticker := time.NewTicker(refreshInterval)
	defer ticker.Stop()

	var retryTimer *time.Timer
	var retryC <-chan time.Time
	backoff := time.Duration(0)
	stopRetry := func() {
		if retryTimer != nil {
			retryTimer.Stop()
			retryTimer = nil
			retryC = nil
		}
	}
	defer stopRetry()

	scheduleRetry := func() {
		if backoff == 0 {
			backoff = minBackoff
		} else {
			backoff = min(backoff*2, maxBackoff)
		}
		stopRetry()
		retryTimer = time.NewTimer(backoff)
		retryC = retryTimer.C
	}

	// Note: a successful warm-up alone does NOT reset backoff. Backoff resets only when
	// a real push succeeds, an explicit Prewarm() arrives, or a connection stayed alive
	// past sustainedConnAge before closing — preventing reconnect storms if a peer closes
	// right after answering the warm-up request.
	warm := func() {
		if err := a.warmAPNs(ctx); err != nil {
			if ctx.Err() == nil {
				slog.Debug("APNs prewarm will retry", "error", err)
				scheduleRetry()
			}
			return
		}
		stopRetry()
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-a.pushOK:
			backoff = 0
			stopRetry()
		case <-a.warmImmediate:
			a.takeCloseEvent()
			backoff = 0
			stopRetry()
			warm()
		case <-a.warmSignal:
			if !a.apnsActive.Load() {
				continue
			}
			closed, sustained := a.takeCloseEvent()
			if !closed {
				continue
			}
			if sustained {
				backoff = 0
				stopRetry()
				warm()
			} else if retryTimer == nil {
				scheduleRetry()
			}
		case <-retryC:
			retryTimer = nil
			retryC = nil
			if a.apnsActive.Load() {
				warm()
			}
		case <-ticker.C:
			if a.apnsActive.Load() {
				warm()
			}
		}
	}
}

func (a *Alerts) warmAPNs(ctx context.Context) error {
	if a.Settings == nil {
		return nil
	}
	settings, err := a.Settings(ctx)
	if err != nil || settings.Push == nil || settings.Push.Key == "" {
		return err
	}
	// Proactively refresh the JWT before the 30-minute ticker reaches the 40-minute hot-path limit.
	if _, err := a.appleToken(settings.Push, 25*time.Minute); err != nil {
		return err
	}
	hosts, err := a.apnsHosts(ctx)
	if err != nil || len(hosts) == 0 {
		return err
	}
	var errs []error
	for _, host := range hosts {
		if !strings.HasPrefix(host, "https://") {
			continue
		}
		if err := a.warmHost(ctx, host); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (a *Alerts) apnsHosts(ctx context.Context) ([]string, error) {
	if a.APNs != "" {
		return []string{a.APNs}, nil
	}
	if a.Store == nil {
		return nil, nil
	}
	targets, err := a.Store.PushTargets(ctx)
	if err != nil {
		return nil, err
	}
	var live, test bool
	for _, t := range targets {
		if t.Environment == "development" {
			test = true
		} else {
			live = true
		}
	}
	hosts := make([]string, 0, 2)
	if live {
		hosts = append(hosts, appleLive)
	}
	if test {
		hosts = append(hosts, appleTest)
	}
	return hosts, nil
}

func hostAddr(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(u.Host); err == nil {
		return u.Host
	}
	if u.Scheme == "https" {
		return net.JoinHostPort(u.Host, "443")
	}
	return net.JoinHostPort(u.Host, "80")
}

func (a *Alerts) warmHost(ctx context.Context, host string) error {
	pool, client := a.currentAPNsClient()
	if pool != nil {
		if addr := hostAddr(host); addr != "" && pool.hasOpenConn(addr) {
			return nil
		}
	}
	warmCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Use GET / (not HEAD /): Apple APNs returns a JSON body on 405 even for HEAD,
	// which causes HTTP/2 clients to reset the stream with PROTOCOL_ERROR.
	req, err := http.NewRequestWithContext(warmCtx, http.MethodGet, host+"/", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	return nil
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

func (a *Alerts) location(name string) *time.Location {
	if name == "" || name == "UTC" {
		return time.UTC
	}
	a.tzMu.RLock()
	zone := a.tzCache[name]
	a.tzMu.RUnlock()
	if zone != nil {
		return zone
	}
	loaded, err := time.LoadLocation(name)
	if err != nil || loaded == nil {
		loaded = time.UTC
	}
	a.tzMu.Lock()
	if a.tzCache == nil {
		a.tzCache = map[string]*time.Location{}
	}
	a.tzCache[name] = loaded
	a.tzMu.Unlock()
	return loaded
}

func (a *Alerts) enqueueMQTT(s *model.MQTTSettings, n news) {
	if a.mqttQueue == nil {
		return
	}
	if s == nil && !a.mqttActive.Load() {
		return
	}
	var copied *model.MQTTSettings
	if s != nil {
		c := *s
		copied = &c
	}
	select {
	case a.mqttQueue <- mqttJob{settings: copied, news: n}:
	default:
		slog.Debug("MQTT queue full, dropping event publish", "event", n.event.ID)
	}
}

func (a *Alerts) runMQTT(ctx context.Context) {
	defer func() {
		a.mqttMu.Lock()
		if a.broker != nil {
			a.broker.Disconnect(250)
			a.broker = nil
			a.mqttActive.Store(false)
		}
		a.mqttMu.Unlock()
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-a.mqttQueue:
			a.publish(job.settings, job.news)
		}
	}
}

func (a *Alerts) handle(ctx context.Context, n news) {
	settings, err := a.Settings(ctx)
	if err != nil {
		slog.Error("no alerts", "error", err)
		return
	}
	// Hand MQTT off asynchronously so a reconnecting or slow broker never delays push alerts.
	a.enqueueMQTT(settings.MQTT, n)
	if n.kind == "ended" {
		return
	}
	rules, err := store.List[model.AlertRule](ctx, a.Store, store.AlertRules)
	if err != nil {
		slog.Error("no alerts", "error", err)
		return
	}
	if len(rules) == 0 {
		return
	}
	zone := a.location(settings.Timezone)
	now := a.now()
	nowInZone := now.In(zone)
	profile := a.Profile()
	var pushActions []model.Action
	var otherRules []model.AlertRule
	for _, rule := range rules {
		if !rule.Fits(n.event, profile, nowInZone) || !a.first(rule, n.event, now) {
			continue
		}
		var nonPush []model.Action
		for _, action := range rule.Actions {
			if action.Kind == "push" {
				pushActions = append(pushActions, action)
			} else {
				nonPush = append(nonPush, action)
			}
		}
		if len(nonPush) > 0 {
			copyRule := rule
			copyRule.Actions = nonPush
			otherRules = append(otherRules, copyRule)
		}
	}
	if len(pushActions) > 0 {
		go func(actions []model.Action) {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			if err := a.pushEvent(ctx, settings, actions, n.event, false); err != nil {
				slog.Error("an alert did not get out", "action", "push", "problem", err.Error())
			}
		}(pushActions)
	}
	for _, rule := range otherRules {
		go func(rule model.AlertRule) {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			for _, result := range a.fire(ctx, settings, rule, n.event, false) {
				if result.Problem != "" {
					slog.Error("an alert did not get out", "rule", rule.Name, "action", result.Action, "problem", result.Problem)
				}
			}
		}(rule)
	}
}

// first says if this rule has to speak: once for each event, and not again during its cooldown.
func (a *Alerts) first(rule model.AlertRule, e model.Event, now time.Time) bool {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if now.Sub(a.lastPrune) >= time.Minute {
		for key, at := range a.fired {
			if now.Sub(at) > time.Hour {
				delete(a.fired, key)
			}
		}
		for key, at := range a.pushed {
			if now.Sub(at) > time.Hour {
				delete(a.pushed, key)
			}
		}
		a.lastPrune = now
	}
	once, camera := rule.ID+"/"+e.ID, rule.ID+"/"+e.CameraID
	if _, done := a.fired[once]; done || now.Sub(a.last[camera]) < time.Duration(rule.CooldownSeconds)*time.Second {
		return false
	}
	a.fired[once], a.last[camera] = now, now
	return true
}

// claimPush claims the single push decision slot for (userID, eventID).
func (a *Alerts) claimPush(userID, eventID string, now time.Time) bool {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if a.pushed == nil {
		a.pushed = map[string]time.Time{}
	}
	key := userID + "/" + eventID
	if _, done := a.pushed[key]; done {
		return false
	}
	a.pushed[key] = now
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
	return a.fire(ctx, settings, rule, model.Event{ID: store.NewID(), CameraID: cameraID, Label: label, StartedAt: a.now().UTC(), Zones: []string{}}, true), nil
}

func (a *Alerts) fire(ctx context.Context, settings model.Settings, rule model.AlertRule, e model.Event, isTest bool) []Result {
	name := settings.Name
	if e.CameraID != "" {
		var c model.Camera
		if err := a.Store.Get(ctx, store.Cameras, e.CameraID, &c); err == nil {
			name = c.Name
		}
	}
	n := len(rule.Actions)
	if n == 0 {
		return []Result{}
	}
	results := make([]Result, n)
	runAction := func(i int, action model.Action) {
		var err error
		switch action.Kind {
		case "push":
			err = a.pushEvent(ctx, settings, []model.Action{action}, e, isTest)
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
		results[i] = r
	}
	if n == 1 {
		runAction(0, rule.Actions[0])
		return results
	}
	// Run actions concurrently so slow email/webhook delivery never delays push notifications.
	var wg sync.WaitGroup
	for i, action := range rule.Actions {
		wg.Go(func() { runAction(i, action) })
	}
	wg.Wait()
	return results
}

// --- push

const (
	appleLive = "https://api.push.apple.com"
	appleTest = "https://api.sandbox.push.apple.com"
)

type apnsAlert struct {
	TitleLocKey string   `json:"title-loc-key"`
	LocKey      string   `json:"loc-key"`
	LocArgs     []string `json:"loc-args"`
}

type apnsAPS struct {
	Alert             apnsAlert `json:"alert"`
	Sound             string    `json:"sound,omitempty"`
	ThreadID          string    `json:"thread-id"`
	Category          string    `json:"category"`
	MutableContent    int       `json:"mutable-content"`
	InterruptionLevel string    `json:"interruption-level"`
}

type apnsMessage struct {
	APS         apnsAPS `json:"aps"`
	EventID     string  `json:"event_id"`
	CameraID    string  `json:"camera_id"`
	Picture     string  `json:"picture,omitempty"`
	QuietIfHome bool    `json:"quiet_if_home,omitempty"`
}

type apnsHeaders struct {
	priority   string
	expiration string
	collapseID string
}

func (a *Alerts) pushEvent(ctx context.Context, settings model.Settings, actions []model.Action, e model.Event, isTest bool) error {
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

	camera := settings.Name
	if e.CameraID != "" {
		var c model.Camera
		if err := a.Store.Get(ctx, store.Cameras, e.CameraID, &c); err == nil {
			camera = c.Name
		}
	}

	type recipient struct {
		target       store.Push
		session      *access.Session
		wantsPicture bool
	}
	byUser := map[string][]recipient{}
	userOrder := []string{}
	anyWantsPicture := false
	isProblem := isProblemLabel(e.Label)

	for _, target := range targets {
		session, err := a.Access.ByID(ctx, target.TokenID)
		if err != nil || e.CameraID != "" && !session.Sees(e.CameraID) {
			continue
		}
		matched := false
		wantsPicture := false
		for _, action := range actions {
			if action.UserIDs != nil {
				if !slices.Contains(action.UserIDs, target.UserID) {
					continue
				}
			} else if isProblem && !session.Can("admin") {
				// Who can repair it hears of a problem, and the family does not, unless a rule names them.
				continue
			}
			matched = true
			if action.Picture == nil || *action.Picture {
				wantsPicture = true
			}
		}
		if !matched {
			continue
		}
		if _, exists := byUser[target.UserID]; !exists {
			userOrder = append(userOrder, target.UserID)
		}
		byUser[target.UserID] = append(byUser[target.UserID], recipient{
			target:       target,
			session:      session,
			wantsPicture: wantsPicture,
		})
		if wantsPicture {
			anyWantsPicture = true
		}
	}
	if len(userOrder) == 0 {
		return errors.New("no phone has notifications turned on")
	}

	now := a.now()
	if !isTest {
		claimed := userOrder[:0]
		for _, uid := range userOrder {
			if a.claimPush(uid, e.ID, now) {
				claimed = append(claimed, uid)
			} else {
				delete(byUser, uid)
			}
		}
		userOrder = claimed
		if len(userOrder) == 0 {
			return nil
		}
	}

	slices.Sort(userOrder)

	hasPicture := false
	if anyWantsPicture && a.Picture != nil {
		_, err := os.Stat(a.Picture(e.ID))
		hasPicture = err == nil
	}

	words := e.Label
	if !slices.Contains(inApp, words) {
		words = "other"
	}

	// Load shared presence / mute context once for this dispatch (skipped for rule tests and system alerts).
	var (
		sharedLookupErr   error
		presenceByUser    map[string]store.Presence
		householdPresence []store.Presence
		cameraMutes       map[string]time.Time
	)
	if !isTest && !isProblem {
		users, usersErr := store.List[model.User](ctx, a.Store, store.Users)
		allPres, presErr := a.Store.AllPresence(ctx)
		var mutesErr error
		if e.CameraID != "" {
			cameraMutes, mutesErr = a.Store.CameraMutes(ctx, e.CameraID, now)
		}
		sharedLookupErr = errors.Join(usersErr, presErr, mutesErr)
		if sharedLookupErr == nil {
			unrestricted := map[string]bool{}
			for _, u := range users {
				if u.CameraIDs == nil {
					unrestricted[u.ID] = true
				}
			}
			presenceByUser = make(map[string]store.Presence, len(allPres))
			for _, p := range allPres {
				presenceByUser[p.UserID] = p
				if unrestricted[p.UserID] {
					householdPresence = append(householdPresence, p)
				}
			}
		}
	}

	type userPlan struct {
		userID      string
		decision    Decision
		ownPresence *store.Presence
		backoffKey  BackoffKey
		loudGen     uint64
	}
	plans := make(map[string]userPlan, len(userOrder))
	backedOffFromQuietIfHome := map[string]time.Time{}
	var pendingChallenges []ChallengeTarget
	zone := a.location(settings.Timezone)
	tracker := a.presenceTracker()
	bk := a.backoffTracker()

	for _, uid := range userOrder {
		recs := byUser[uid]
		user := recs[0].session.User
		prefs := model.NewNotificationPrefs()
		var prefsErr error
		if !isTest && !isProblem {
			if err := a.Store.Get(ctx, store.Notifications, uid, &prefs); err != nil && !errors.Is(err, store.ErrNotFound) {
				prefsErr = err
			}
		}
		lookupErr := errors.Join(sharedLookupErr, prefsErr)
		var ownPres *store.Presence
		if p, ok := presenceByUser[uid]; ok {
			cp := p
			ownPres = &cp
		}
		_, muted := cameraMutes[uid]

		dec := Decide(DecideInput{
			Now:           now,
			Location:      zone,
			Event:         e,
			User:          user,
			IsTest:        isTest,
			LookupErr:     lookupErr,
			Prefs:         prefs,
			Muted:         muted,
			OwnPresence:   ownPres,
			OtherHome:     householdPresence,
			IsTrustedHome: tracker.IsTrustedHome,
		})
		if len(dec.ChallengeUsers) > 0 {
			pendingChallenges = append(pendingChallenges, dec.ChallengeUsers...)
		}

		plan := userPlan{userID: uid, decision: dec, ownPresence: ownPres}
		if dec.Delivery == DeliveryLoud && !isTest && lookupErr == nil {
			key := BackoffKey{UserID: uid, CameraID: e.CameraID, IsPerson: e.Label == "person"}
			loud, gen, lastLoudAt := bk.Allow(key, now)
			if !loud {
				if dec.QuietIfHome {
					backedOffFromQuietIfHome[uid] = lastLoudAt
				}
				plan.decision.Delivery = DeliveryQuiet
				plan.decision.QuietIfHome = false
			} else {
				plan.backoffKey = key
				plan.loudGen = gen
			}
		}
		plans[uid] = plan
	}

	// Start 30 s LAN-proof challenges for household members whose home claim quieted another user.
	for _, ct := range pendingChallenges {
		if lastLoudAt, backedOff := backedOffFromQuietIfHome[ct.UserID]; backedOff && tracker.ProvedLANSince(ct.UserID, ct.TokenID, lastLoudAt) {
			continue
		}
		tracker.StartChallenge(ct.UserID, ct.TokenID, now)
	}

	loudExpiration := strconv.FormatInt(now.Add(time.Hour).Unix(), 10)
	pushSettings := settings.Push

	type job struct {
		userID string
		rec    recipient
		plan   userPlan
	}
	jobs := make([]job, 0, len(targets))
	for _, uid := range userOrder {
		plan := plans[uid]
		for _, rec := range byUser[uid] {
			jobs = append(jobs, job{userID: uid, rec: rec, plan: plan})
		}
	}

	type outcome struct {
		userID string
		sent   bool
		err    error
	}
	deliverOne := func(j job) outcome {
		msg := apnsMessage{
			APS: apnsAPS{
				Alert: apnsAlert{
					TitleLocKey: "push." + words + ".title",
					LocKey:      "push." + words + ".body",
					LocArgs:     []string{camera},
				},
				ThreadID:       e.CameraID,
				Category:       "EVENT",
				MutableContent: 1,
			},
			EventID:  e.ID,
			CameraID: e.CameraID,
		}
		var headers apnsHeaders
		switch j.plan.decision.Delivery {
		case DeliveryActive:
			msg.APS.InterruptionLevel = "active"
			msg.APS.Sound = "default"
			headers = apnsHeaders{priority: "10", expiration: loudExpiration, collapseID: e.ID}
		case DeliveryQuiet:
			msg.APS.InterruptionLevel = "passive"
			headers = apnsHeaders{priority: "5", expiration: "0", collapseID: "quiet-" + e.CameraID}
		default: // DeliveryLoud
			msg.APS.InterruptionLevel = "time-sensitive"
			msg.APS.Sound = "default"
			headers = apnsHeaders{priority: "10", expiration: loudExpiration, collapseID: e.ID}
			if j.plan.decision.QuietIfHome && (j.plan.ownPresence == nil || j.plan.ownPresence.TokenID == j.rec.target.TokenID) {
				msg.QuietIfHome = true
			}
		}
		if hasPicture && j.rec.wantsPicture {
			// The phone fetches it from the box. Apple sees neither the picture nor a token that opens more than it.
			if media, err := a.Access.PictureToken(ctx, j.rec.session, e.ID); err == nil {
				msg.Picture = "/api/v1/events/" + e.ID + "/thumbnail?access_token=" + media
			}
		}
		if err := a.apns(ctx, pushSettings, bearer, headers, j.rec.target, msg); err != nil {
			return outcome{userID: j.userID, err: err}
		}
		return outcome{userID: j.userID, sent: true}
	}

	outcomes := make([]outcome, len(jobs))
	if len(jobs) == 1 {
		outcomes[0] = deliverOne(jobs[0])
	} else {
		// Fan out across all target phones concurrently over multiplexed HTTP/2 streams.
		var wg sync.WaitGroup
		for i, j := range jobs {
			wg.Go(func() { outcomes[i] = deliverOne(j) })
		}
		wg.Wait()
	}

	sentByUser := map[string]int{}
	var problems []error
	sent := 0
	for _, out := range outcomes {
		if out.sent {
			sent++
			sentByUser[out.userID]++
		} else if out.err != nil {
			problems = append(problems, out.err)
		}
	}
	// If a loud APNs send failed on every phone of a user, reset backoff so failed delivery never eats the buzz slot.
	for _, uid := range userOrder {
		plan := plans[uid]
		if plan.loudGen != 0 && sentByUser[uid] == 0 {
			bk.OnLoudSendFailed(plan.backoffKey, plan.loudGen)
		}
	}
	if sent == 0 && len(problems) == 0 {
		return errors.New("no phone has notifications turned on")
	}
	return errors.Join(problems...)
}

func (a *Alerts) apns(ctx context.Context, pushSettings *model.PushSettings, bearer string, headers apnsHeaders, target store.Push, message apnsMessage) error {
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
	endpoint := host + "/3/device/" + target.Address
	topic := pushSettings.Topic

	deadline := time.Now().Add(a.retryWindow())
	step := a.retryStep()
	maxPause := max(step*10, time.Second)
	pause := time.Duration(0)
	var retriedToken bool

	waitRetry := func() bool {
		if pause == 0 {
			pause = step
			return ctx.Err() == nil && time.Now().Before(deadline)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false
		}
		delay := min(pause, remaining)
		pause = min(pause*2, maxPause)
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return time.Now().Before(deadline)
		}
	}

	for attempt := 0; ; attempt++ {
		pool, client := a.currentAPNsClient()
		reqCtx := ctx
		var cancelAttempt context.CancelFunc
		if attempt == 0 && pool != nil {
			// Cap only the first attempt on a pooled connection so a silently dead H2 socket
			// fails over at ~3 s, while retries allow slow Apple responses (> 3 s) to complete.
			reqCtx, cancelAttempt = context.WithTimeout(ctx, a.firstAttemptTimeout())
		} else if rem := time.Until(deadline); rem > 0 {
			reqCtx, cancelAttempt = context.WithTimeout(ctx, rem)
		} else {
			if attempt > 0 && ctx.Err() == nil {
				a.scheduleWarmRetry()
			}
			return errors.New("cannot reach Apple: retry deadline exceeded")
		}
		r, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(data))
		if err != nil {
			if cancelAttempt != nil {
				cancelAttempt()
			}
			return err
		}
		r.Header.Set("authorization", "bearer "+bearer)
		r.Header.Set("apns-topic", topic)
		r.Header.Set("apns-push-type", "alert")
		r.Header.Set("apns-priority", headers.priority)
		r.Header.Set("apns-expiration", headers.expiration)
		r.Header.Set("apns-collapse-id", headers.collapseID)

		w, err := client.Do(r)
		if err != nil {
			attemptTimedOut := cancelAttempt != nil && reqCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil
			if cancelAttempt != nil {
				cancelAttempt()
			}
			if attempt > 0 && ctx.Err() == nil {
				a.scheduleWarmRetry()
			}
			if ctx.Err() == nil && (attemptTimedOut || (pool != nil && pool.isRetired()) || retryableAPNsError(err)) {
				if pool != nil && (attempt == 0 || pool.hasAnyOpenConn()) {
					a.replaceAPNsPool(pool)
				}
				if waitRetry() {
					continue
				}
			}
			return fmt.Errorf("cannot reach Apple: %w", err)
		}
		if w.StatusCode == http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(w.Body, 4096))
			w.Body.Close()
			if cancelAttempt != nil {
				cancelAttempt()
			}
			if pool != nil {
				pool.pushSeq.Add(1)
			}
			a.noteAPNsSuccess()
			return nil
		}
		var why struct{ Reason string }
		_ = json.NewDecoder(io.LimitReader(w.Body, 10_000)).Decode(&why)
		_, _ = io.Copy(io.Discard, io.LimitReader(w.Body, 4096))
		w.Body.Close()
		if cancelAttempt != nil {
			cancelAttempt()
		}
		if ctx.Err() == nil && w.StatusCode == http.StatusBadRequest && why.Reason == "IdleTimeout" {
			if pool != nil {
				a.replaceAPNsPool(pool)
			}
			if waitRetry() {
				continue
			}
		}
		if !retriedToken && ctx.Err() == nil && w.StatusCode == http.StatusForbidden && why.Reason == "ExpiredProviderToken" {
			retriedToken = true
			a.invalidateBearer(bearer)
			if fresh, signErr := a.apple(pushSettings); signErr == nil {
				bearer = fresh
				continue
			}
		}
		if w.StatusCode == http.StatusGone || why.Reason == "BadDeviceToken" || why.Reason == "Unregistered" { // the app was deleted
			a.Store.DeletePush(ctx, target.TokenID)
		}
		return fmt.Errorf("apple refused: %d %s", w.StatusCode, why.Reason)
	}
}

func retryableAPNsError(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "GOAWAY") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "client connection lost") ||
		strings.Contains(msg, "client connection force closed") ||
		strings.Contains(msg, "timeout awaiting response headers") ||
		strings.Contains(msg, "server closed idle connection") ||
		strings.Contains(msg, "use of closed network connection")
}

// apple signs the login for Apple's servers. Apple wants a new one at least each hour, but not often.
func (a *Alerts) apple(p *model.PushSettings) (string, error) {
	return a.appleToken(p, 40*time.Minute)
}

func (a *Alerts) invalidateBearer(rejected string) {
	a.jwtMu.Lock()
	if a.bearer == rejected {
		a.bearer = ""
		a.signed = time.Time{}
	}
	a.jwtMu.Unlock()
}

func (a *Alerts) appleToken(p *model.PushSettings, maxAge time.Duration) (string, error) {
	a.jwtMu.RLock()
	if a.bearer != "" && a.keyID == p.KeyID && a.teamID == p.TeamID && a.keyPEM == p.Key && time.Since(a.signed) < maxAge {
		bearer := a.bearer
		a.jwtMu.RUnlock()
		return bearer, nil
	}
	a.jwtMu.RUnlock()

	a.jwtMu.Lock()
	defer a.jwtMu.Unlock()
	if a.bearer != "" && a.keyID == p.KeyID && a.teamID == p.TeamID && a.keyPEM == p.Key && time.Since(a.signed) < maxAge {
		return a.bearer, nil
	}
	key := a.signingKey
	if key == nil || a.keyPEM != p.Key {
		var err error
		key, err = AppleKey(p.Key)
		if err != nil {
			return "", err
		}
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
	var seal [64]byte
	r.FillBytes(seal[:32])
	s.FillBytes(seal[32:])
	a.bearer = text + "." + base64.RawURLEncoding.EncodeToString(seal[:])
	a.signed = time.Now()
	a.keyID, a.teamID, a.keyPEM, a.signingKey = p.KeyID, p.TeamID, p.Key, key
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
	_, _ = io.Copy(io.Discard, io.LimitReader(w.Body, 4096))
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
	zone := a.location(settings.Timezone)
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
	a.mqttMu.Lock()
	defer a.mqttMu.Unlock()
	config, _ := json.Marshal(s)
	if a.config == string(config) {
		return a.broker
	}
	if a.broker != nil {
		a.broker.Disconnect(100)
	}
	a.broker, a.config = nil, string(config)
	if s == nil {
		a.mqttActive.Store(false)
		return nil
	}
	state := s.Prefix + "/state"
	options := mqtt.NewClientOptions().AddBroker(s.URL).SetClientID("jiris-"+store.NewID()[:6]).SetUsername(s.Username).SetPassword(s.Password).
		SetConnectRetry(true).SetConnectRetryInterval(15*time.Second).SetConnectTimeout(10*time.Second).SetWriteTimeout(10*time.Second).
		SetWill(state, "offline", 1, true).SetOnConnectHandler(func(c mqtt.Client) { c.Publish(state, 1, true, "online") })
	a.broker = mqtt.NewClient(options)
	a.mqttActive.Store(true)
	a.broker.Connect()
	return a.broker
}

// publish sends every event to the broker, so that a home automation needs no rule here.
func (a *Alerts) publish(s *model.MQTTSettings, n news) {
	broker := a.connection(s)
	if broker == nil || !broker.IsConnectionOpen() {
		return
	}
	data, _ := json.Marshal(map[string]any{"kind": n.kind, "event": n.event})
	broker.Publish(s.Prefix+"/events", 0, false, data)
	if n.event.CameraID != "" && n.kind != "updated" {
		state := map[string]string{"started": "ON", "ended": "OFF"}[n.kind]
		broker.Publish(s.Prefix+"/cameras/"+n.event.CameraID+"/"+n.event.Label, 0, false, state)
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
