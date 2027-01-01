// Package api is the HTTP server of api/openapi.yaml.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/agent"
	"github.com/Kron00/jiris/internal/alert"
	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/detect"
	"github.com/Kron00/jiris/internal/export"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/record"
	"github.com/Kron00/jiris/internal/store"
	"github.com/Kron00/jiris/internal/strip"
	"github.com/Kron00/jiris/internal/watch"
)

// Server answers requests.
type Server struct {
	Version string
	// Fingerprint of the certificate for the direct way at home, and its port.
	Fingerprint, LocalPort string
	BoxName                string
	Store                  *store.Store
	Access                 *access.Access
	Cameras                *cameras.Manager
	Events                 *Stream
	WebRTC                 *cameras.WebRTC
	Watcher                *watch.Watcher
	Alerts                 *alert.Alerts
	Exports                *export.Exports
	Strips                 *strip.Strips
	Detector               *detect.Client // may be nil
	// Apply hands the settings to the parts of the system outside of this program. May be nil.
	Apply func(model.Settings) error
	// Data is the folder of the small files that this program and the updater share.
	Data string
	// For tests. Nil uses the real clock, real local network interfaces, and SetupDone file.
	Now          func() time.Time
	LocalSubnets func() []netip.Prefix
	SetupReady   func() bool

	refreshing sync.Mutex
	applied    map[string]bool        // the cameras that run
	active     atomic.Pointer[string] // the profile
	usage      usage
	started    time.Time
	reported   map[string]bool // problems that somebody heard of
	streaming  sync.Mutex
	streams    map[string]int // how many direct streams each token has
	thumbs     thumbCache
	resizer    resizeLimiter
}

type problem struct {
	status        int
	code, message string
	field         string
}

func (p *problem) Error() string { return p.message }

func fail(status int, code, message string) error {
	return &problem{status: status, code: code, message: message}
}

type handler func(w http.ResponseWriter, r *http.Request, s *access.Session) error

// Handler is the whole API.
func (a *Server) Handler() http.Handler {
	a.started = time.Now().UTC()
	mux := http.NewServeMux()
	open := func(pattern string, h handler) { mux.Handle(pattern, a.wrap("", h)) }
	viewer := func(pattern string, h handler) { mux.Handle(pattern, a.wrap("viewer", h)) }
	operator := func(pattern string, h handler) { mux.Handle(pattern, a.wrap("operator", h)) }
	admin := func(pattern string, h handler) { mux.Handle(pattern, a.wrap("admin", h)) }

	open("GET /api/v1/health", a.getHealth)
	open("POST /api/v1/pair", a.pair)
	open("POST /api/v1/login", a.login)
	viewer("POST /api/v1/logout", a.logout)
	viewer("GET /api/v1/me", a.getMe)
	viewer("PUT /api/v1/me/password", a.setPassword)
	viewer("PUT /api/v1/me/push", a.setPush)
	viewer("DELETE /api/v1/me/push", a.deletePush)
	viewer("GET /api/v1/me/notifications", a.getNotifications)
	viewer("PATCH /api/v1/me/notifications", a.updateNotifications)
	viewer("PUT /api/v1/me/presence", a.setPresence)
	viewer("DELETE /api/v1/me/presence", a.deletePresence)
	viewer("PUT /api/v1/me/mutes/{id}", a.muteCamera)
	viewer("DELETE /api/v1/me/mutes/{id}", a.unmuteCamera)
	viewer("GET /api/v1/local", a.getLocal)
	viewer("POST /api/v1/pairing-codes", a.createPairingCode)
	admin("GET /api/v1/users", a.listUsers)
	admin("POST /api/v1/users", a.createUser)
	admin("PATCH /api/v1/users/{id}", a.updateUser)
	admin("DELETE /api/v1/users/{id}", a.deleteUser)
	admin("POST /api/v1/users/{id}/sign-out", a.signOutUser)
	admin("GET /api/v1/tokens", a.listTokens)
	admin("POST /api/v1/tokens", a.createToken)
	admin("DELETE /api/v1/tokens/{id}", a.deleteToken)
	viewer("GET /api/v1/cameras", a.listCameras)
	admin("POST /api/v1/cameras", a.createCamera)
	admin("PUT /api/v1/cameras/order", a.orderCameras)
	admin("POST /api/v1/cameras/discover", a.discoverCameras)
	admin("POST /api/v1/cameras/probe", a.probeCamera)
	viewer("GET /api/v1/cameras/{id}", a.getCamera)
	admin("PATCH /api/v1/cameras/{id}", a.updateCamera)
	admin("DELETE /api/v1/cameras/{id}", a.deleteCamera)
	viewer("GET /api/v1/cameras/{id}/snapshot", a.snapshot)
	viewer("POST /api/v1/cameras/{id}/live/whep", a.startCall)
	viewer("DELETE /api/v1/cameras/{id}/live/whep/{call}", a.endCall)
	viewer("GET /api/v1/cameras/{id}/live/stream", a.streamLive)
	viewer("GET /api/v1/cameras/{id}/live/{file}", a.liveHLS)
	viewer("POST /api/v1/media-token", a.mediaToken)
	viewer("GET /api/v1/timeline", a.getTimeline)
	viewer("GET /api/v1/cameras/{id}/recording/stream", a.streamRecording)
	viewer("GET /api/v1/cameras/{id}/recording/strip", a.getStrip)
	viewer("GET /api/v1/cameras/{id}/recording/index.m3u8", a.playRecording)
	viewer("GET /api/v1/cameras/{id}/recording/file/{start}", a.recordingFile)
	viewer("GET /api/v1/stream", a.openStream)
	viewer("GET /api/v1/events", a.listEvents)
	viewer("GET /api/v1/events/{id}", a.getEvent)
	viewer("PATCH /api/v1/events/{id}", a.updateEvent)
	operator("DELETE /api/v1/events/{id}", a.deleteEvent)
	viewer("GET /api/v1/events/{id}/thumbnail", a.thumbnail)
	viewer("GET /api/v1/exports", a.listExports)
	viewer("POST /api/v1/exports", a.createExport)
	viewer("GET /api/v1/exports/{id}", a.getExport)
	viewer("DELETE /api/v1/exports/{id}", a.deleteExport)
	viewer("GET /api/v1/exports/{id}/file", a.downloadExport)
	viewer("GET /api/v1/profiles", a.listProfiles)
	admin("POST /api/v1/profiles", a.createProfile)
	admin("PATCH /api/v1/profiles/{id}", a.updateProfile)
	admin("DELETE /api/v1/profiles/{id}", a.deleteProfile)
	operator("POST /api/v1/profiles/{id}/activate", a.activateProfile)
	admin("GET /api/v1/alert-rules", a.listAlertRules)
	admin("POST /api/v1/alert-rules", a.createAlertRule)
	admin("PATCH /api/v1/alert-rules/{id}", a.updateAlertRule)
	admin("DELETE /api/v1/alert-rules/{id}", a.deleteAlertRule)
	admin("POST /api/v1/alert-rules/{id}/test", a.testAlertRule)
	admin("GET /api/v1/detectors", a.listDetectors)
	admin("GET /api/v1/detection", a.getDetection)
	admin("PATCH /api/v1/detection", a.updateDetection)
	admin("GET /api/v1/system", a.getSystem)
	admin("GET /api/v1/update", a.getUpdate)
	admin("POST /api/v1/update", a.startUpdate)
	admin("GET /api/v1/settings", a.getSettings)
	admin("PATCH /api/v1/settings", a.updateSettings)
	admin("GET /api/v1/changes", a.listChanges)
	admin("POST /api/v1/changes/{id}/undo", a.undoChange)
	mux.Handle("GET /.well-known/apple-app-site-association", a.wrap("", a.getAppSite))
	mux.Handle("/mcp", a.agents(agent.Handler(a.Version, mux)))
	mux.Handle("/", a.wrap("", func(http.ResponseWriter, *http.Request, *access.Session) error {
		return fail(http.StatusNotFound, "not_found", "there is nothing at this address")
	}))
	display := a.displayHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fromDisplay(r) {
			display.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

var errTailscale = fail(http.StatusForbidden, "use_tailscale", "agents come over Tailscale")

func fromInternet(r *http.Request) bool { return r.Context().Value(tunnelKey{}) != nil }

// agents lets only somebody with a token in, and nobody from the internet.
func (a *Server) agents(tools http.Handler) http.Handler {
	return a.wrap("viewer", func(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
		if fromInternet(r) {
			return errTailscale
		}
		tools.ServeHTTP(w, agent.From(r))
		return nil
	})
}

func (a *Server) wrap(role string, h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !protected(r) { // before the token is even looked at
			writeError(w, r, fail(http.StatusForbidden, "use_https", "use the HTTPS port, so that nobody on the network can read along"))
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var session *access.Session
		if role != "" {
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			var err error
			if r.Context().Value(localKey{}) != nil {
				session, err = a.Access.Local(r.Context())
			} else if media := forMedia(r); !ok && media != "" {
				picture := ""
				if strings.HasSuffix(r.URL.Path, "/thumbnail") {
					picture = r.PathValue("id")
				}
				session, err = a.Access.CheckMedia(r.Context(), media, picture)
			} else if !ok {
				err = access.ErrWrong
			} else {
				session, err = a.Access.Check(r.Context(), token)
			}
			if errors.Is(err, access.ErrWrong) {
				err = fail(http.StatusUnauthorized, "signed_out", "sign in first")
			} else if err == nil && session.Agent && fromInternet(r) {
				err = errTailscale // tokens of agents are in files and logs, and never end
			} else if err == nil && !session.Can(role) {
				err = model.ErrForbidden
			}
			if err != nil {
				writeError(w, r, err)
				return
			}
		}
		if session != nil && !session.Agent {
			a.Access.Seen(address(r))
		}
		w = &unshared{ResponseWriter: w}
		if err := h(w, r, session); err != nil {
			writeError(w, r, err)
		}
	})
}

// unshared makes sure that nobody on the way keeps a copy: Cloudflare would store video that its answer
// calls public, and the library for HLS does that. Only the phone itself may keep something.
type unshared struct {
	http.ResponseWriter
	begun bool
}

func (u *unshared) WriteHeader(status int) {
	if !u.begun {
		u.begun = true
		if !strings.HasPrefix(u.Header().Get("Cache-Control"), "private") {
			u.Header().Set("Cache-Control", "no-store")
		}
	}
	u.ResponseWriter.WriteHeader(status)
}

func (u *unshared) Write(p []byte) (int, error) {
	if !u.begun {
		u.WriteHeader(http.StatusOK)
	}
	return u.ResponseWriter.Write(p)
}

// ReadFrom lets the kernel send files.
func (u *unshared) ReadFrom(r io.Reader) (int64, error) {
	if !u.begun {
		u.WriteHeader(http.StatusOK)
	}
	return io.Copy(u.ResponseWriter, r)
}

// Unwrap is for http.ResponseController.
func (u *unshared) Unwrap() http.ResponseWriter { return u.ResponseWriter }

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var p *problem
	var invalid *model.Invalid
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &p):
	case errors.As(err, &invalid):
		p = &problem{422, invalid.Code, invalid.Message, invalid.Field}
	case errors.As(err, &tooLarge):
		p = &problem{status: 413, code: "too_large", message: "the request is too large"}
	case errors.Is(err, store.ErrNotFound):
		p = &problem{status: 404, code: "not_found", message: "it does not exist"}
	case errors.Is(err, store.ErrConflict):
		p = &problem{status: 409, code: "changed_since", message: "it was changed again after that"}
	case errors.Is(err, model.ErrForbidden):
		p = &problem{status: 403, code: "forbidden", message: "your role does not allow this"}
	case errors.Is(err, access.ErrWrong):
		p = &problem{status: 401, code: "wrong_login", message: "the name, password or code is wrong"}
	case errors.Is(err, access.ErrTooMany):
		p = &problem{status: 429, code: "too_many_tries", message: "too many wrong tries, wait a moment"}
	case errors.Is(err, cameras.ErrBusy):
		p = &problem{status: 429, code: "too_many_viewers", message: "too many live connections, close some"}
	case errors.Is(err, cameras.ErrOffline):
		p = &problem{status: 503, code: "camera_offline", message: "the camera sends no picture now"}
	case errors.Is(err, cameras.ErrOffer):
		p = &problem{status: 406, code: "use_hls", message: "this camera and this phone have no WebRTC format in common"}
	case r.Context().Err() != nil:
		return // the app went away
	default:
		slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		p = &problem{status: 500, code: "internal", message: "something went wrong in the recorder"}
	}
	body := map[string]string{"code": p.code, "message": p.message}
	if p.field != "" {
		body["field"] = p.field
	}
	reply(w, p.status, body)
}

func reply(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(v)
}

func none(w http.ResponseWriter) error { w.WriteHeader(http.StatusNoContent); return nil }

func read(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields() // an agent that misspells a setting must hear about it
	if err := d.Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		return fail(http.StatusUnprocessableEntity, "invalid", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// patch reads a request into an object that has values already.
func patch(r *http.Request, v any) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	var invalid *model.Invalid
	if err := model.Patch(v, body); err != nil && !errors.As(err, &invalid) {
		return fail(http.StatusUnprocessableEntity, "invalid", strings.TrimPrefix(err.Error(), "json: "))
	} else if err != nil {
		return err
	}
	return nil
}

type (
	tunnelKey  struct{}
	localKey   struct{}
	displayKey struct{}
)

// Entrance notes which Unix socket a connection arrived on: local is for root on this PC,
// display is the restricted read-only socket for the local screen, and any other Unix socket
// is treated as the Cloudflare tunnel (untrusted internet). Use it as http.Server.ConnContext.
func Entrance(local, display string) func(context.Context, net.Conn) context.Context {
	return func(ctx context.Context, c net.Conn) context.Context {
		if _, ok := c.(*net.UnixConn); !ok {
			return ctx
		}
		addr := c.LocalAddr().String()
		// Check display before local so a misconfigured identical path fails closed (read-only).
		if display != "" && addr == display {
			return context.WithValue(ctx, displayKey{}, true)
		}
		if local != "" && addr == local {
			return context.WithValue(ctx, localKey{}, true)
		}
		return context.WithValue(ctx, tunnelKey{}, true)
	}
}

func fromDisplay(r *http.Request) bool { return r.Context().Value(displayKey{}) != nil }

// address is who asks. Cloudflare's header counts only in the tunnel. Anybody else could make it up.
func address(r *http.Request) string {
	if fromInternet(r) {
		return "tunnel " + r.Header.Get("CF-Connecting-IP")
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *Server) getHealth(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	if fromInternet(r) { // a burglar does not need to know when nothing is recorded
		return reply(w, 200, map[string]any{"ok": true})
	}
	body := map[string]any{"ok": true, "version": a.Version}
	if err := a.Cameras.Healthy(); err != nil {
		slog.Error("not healthy", "error", err)
		body["ok"], body["problem"] = false, "recordings cannot be written"
	}
	return reply(w, 200, body)
}

// --- access

type newToken struct {
	ID      string `json:"id"`
	Token   string `json:"token"`
	Role    string `json:"role"`
	BoxName string `json:"box_name"`
}

func (a *Server) token(w http.ResponseWriter, status int, secret string, s *access.Session) error {
	return reply(w, status, newToken{s.TokenID, secret, s.Role, a.BoxName})
}

func (a *Server) pair(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	var in struct {
		Code       string      `json:"code"`
		DeviceName string      `json:"device_name"`
		Push       *pushTarget `json:"push"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	secret, s, err := a.Access.UseCode(r.Context(), address(r), in.Code, in.DeviceName)
	if err != nil {
		return err
	}
	if err := a.savePush(r.Context(), s, in.Push); err != nil {
		slog.Warn("a phone signed in without notifications", "error", err) // the code is used up, so go on
	}
	return a.token(w, 200, secret, s)
}

func (a *Server) login(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	var in struct {
		Username   string      `json:"username"`
		Password   string      `json:"password"`
		DeviceName string      `json:"device_name"`
		Push       *pushTarget `json:"push"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	secret, s, err := a.Access.Login(r.Context(), address(r), in.Username, in.Password, in.DeviceName)
	if err != nil {
		return err
	}
	if err := a.savePush(r.Context(), s, in.Push); err != nil {
		slog.Warn("a phone signed in without notifications", "error", err)
	}
	return a.token(w, 200, secret, s)
}

func (a *Server) logout(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	hadPresence := false
	if p, err := a.Store.Presence(r.Context(), s.User.ID); err == nil && p.TokenID == s.TokenID {
		hadPresence = true
	}
	if err := a.Store.DeleteToken(r.Context(), s.TokenID); err != nil {
		return err
	}
	if hadPresence && a.Alerts != nil {
		a.Alerts.OnPresenceDelete(s.User.ID)
	}
	return none(w)
}

type publicUser struct {
	ID        string   `json:"id"`
	Username  string   `json:"username"`
	Role      string   `json:"role"`
	CameraIDs []string `json:"camera_ids"`
}

func public(u model.User) publicUser { return publicUser{u.ID, u.Username, u.Role, u.CameraIDs} }

func (a *Server) getMe(w http.ResponseWriter, _ *http.Request, s *access.Session) error {
	me := public(s.User)
	me.Role = s.Role
	return reply(w, 200, me)
}

func (a *Server) setPassword(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in struct {
		Current  string `json:"current"`
		Password string `json:"password"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	if s.Agent {
		return model.ErrForbidden
	}
	if len([]rune(in.Password)) < 10 {
		return &model.Invalid{Code: "password_short", Field: "password", Message: "use 10 characters or more"}
	}
	hash, err := a.Access.SetPassword(r.Context(), address(r), s.User, in.Current, in.Password)
	if err != nil {
		return err
	}
	err = edit(r.Context(), a.Store, s.Actor(), "setPassword", store.Users, s.User.ID, func(u *model.User) error { u.PasswordHash = hash; return nil })
	if err != nil {
		return err
	}
	if s.User.PasswordHash != "" { // whoever had the old one, or a lost phone, is out
		if err := a.Store.SignOutOthers(r.Context(), s.User.ID, s.TokenID); err != nil {
			return err
		}
		if a.Alerts != nil {
			if _, err := a.Store.Presence(r.Context(), s.User.ID); errors.Is(err, store.ErrNotFound) {
				a.Alerts.OnPresenceDelete(s.User.ID)
			}
		}
	}
	return none(w)
}

// edit changes an object that exists.
func edit[T any](ctx context.Context, s *store.Store, by store.Actor, operation, kind, id string, f func(*T) error) error {
	return s.Edit(ctx, by, operation, kind, id, func(now json.RawMessage) (any, error) {
		if now == nil {
			return nil, store.ErrNotFound
		}
		var v T
		if err := json.Unmarshal(now, &v); err != nil {
			return nil, err
		}
		return v, f(&v)
	})
}

func (a *Server) createPairingCode(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in struct {
		UserID     string `json:"user_id"`
		Invitation bool   `json:"invitation"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	// A code gives the full role of its user, so an agent with less must not make one.
	if in.UserID == "" {
		in.UserID = s.User.ID
	}
	if in.UserID != s.User.ID && !s.Can("admin") || s.Role != s.User.Role {
		return model.ErrForbidden
	}
	var user model.User
	if err := a.Store.Get(r.Context(), store.Users, in.UserID, &user); err != nil {
		return err
	}
	valid := 10 * time.Minute
	if in.Invitation {
		valid = 7 * 24 * time.Hour
	}
	code, until, err := a.Access.NewCode(r.Context(), user.ID, s.TokenID, valid)
	if err != nil {
		return err
	}
	settings, err := a.Settings(r.Context())
	if err != nil {
		return err
	}
	query := url.Values{"code": {code}}
	if local := a.localAddresses(); settings.Remote.Enabled {
		query.Set("host", settings.Remote.Address) // the phone of a relative is seldom at home
	} else if len(local) > 0 && a.Fingerprint != "" {
		query.Set("host", local[0])
		query.Set("fp", a.Fingerprint)
	} else {
		query.Set("host", r.Host)
	}
	link := "jiris://pair?" + query.Encode()
	return reply(w, 201, map[string]any{"code": code, "link": link, "expires_at": until.UTC()})
}

func (a *Server) listUsers(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	users, err := store.List[model.User](r.Context(), a.Store, store.Users)
	if err != nil {
		return err
	}
	list := make([]publicUser, len(users))
	for i, u := range users {
		list[i] = public(u)
	}
	return reply(w, 200, list)
}

type userInput struct {
	Username  *string         `json:"username"`
	Role      *string         `json:"role"`
	CameraIDs json.RawMessage `json:"camera_ids"`
}

func (in userInput) into(u *model.User) error {
	if in.Username != nil {
		u.Username = *in.Username
	}
	if in.Role != nil {
		u.Role = *in.Role
	}
	if in.CameraIDs != nil {
		u.CameraIDs = nil
		if err := json.Unmarshal(in.CameraIDs, &u.CameraIDs); err != nil {
			return &model.Invalid{Code: "invalid", Field: "camera_ids", Message: "use a list of camera IDs, or null for all"}
		}
	}
	return u.Check()
}

func (a *Server) nameIsFree(ctx context.Context, u model.User) error {
	users, err := store.List[model.User](ctx, a.Store, store.Users)
	for _, other := range users {
		if other.ID != u.ID && strings.EqualFold(other.Username, u.Username) {
			return &model.Invalid{Code: "name_taken", Field: "username", Message: "another user has this name"}
		}
	}
	return err
}

func (a *Server) createUser(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in userInput
	if err := read(r, &in); err != nil {
		return err
	}
	user := model.User{ID: store.NewID(), Role: "viewer"}
	if err := in.into(&user); err != nil {
		return err
	}
	if err := a.nameIsFree(r.Context(), user); err != nil {
		return err
	}
	if err := a.Store.Create(r.Context(), s.Actor(), "createUser", store.Users, user.ID, user); err != nil {
		return err
	}
	return reply(w, 201, public(user))
}

// lastAdmin stops a change that would lock everybody out.
func (a *Server) lastAdmin(ctx context.Context, id string) error {
	users, err := store.List[model.User](ctx, a.Store, store.Users)
	if err != nil {
		return err
	}
	for _, u := range users {
		if u.ID != id && u.Role == "admin" {
			return nil
		}
	}
	return fail(http.StatusConflict, "last_admin", "this is the last admin")
}

func (a *Server) updateUser(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in userInput
	if err := read(r, &in); err != nil {
		return err
	}
	id := r.PathValue("id")
	if in.Role != nil && *in.Role != "admin" {
		if err := a.lastAdmin(r.Context(), id); err != nil {
			return err
		}
	}
	var saved model.User
	err := edit(r.Context(), a.Store, s.Actor(), "updateUser", store.Users, id, func(u *model.User) error {
		err := in.into(u)
		saved = *u
		return err
	})
	if err != nil {
		return err
	}
	return reply(w, 200, public(saved))
}

func (a *Server) deleteUser(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	if err := a.lastAdmin(r.Context(), id); err != nil {
		return err
	}
	if err := a.remove(r.Context(), s, "deleteUser", store.Users, id); err != nil {
		return err
	}
	if err := a.Store.SignOut(r.Context(), id, ""); err != nil {
		return err
	}
	if err := a.Store.ForgetUser(r.Context(), id); err != nil {
		return err
	}
	if a.Alerts != nil {
		a.Alerts.OnUserDeleted(id)
	}
	return none(w)
}

// signOutUser is for a lost phone. It ends everything with which the phone, or something that it made,
// could come back: all phones and agents of the user, open codes, and the password.
func (a *Server) signOutUser(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	err := edit(r.Context(), a.Store, s.Actor(), "signOutUser", store.Users, id, func(u *model.User) error { u.PasswordHash = ""; return nil })
	if err != nil {
		return err
	}
	if err := a.Store.SignOut(r.Context(), id, s.TokenID); err != nil {
		return err
	}
	if a.Alerts != nil {
		if _, err := a.Store.Presence(r.Context(), id); errors.Is(err, store.ErrNotFound) {
			a.Alerts.OnPresenceDelete(id)
		}
	}
	return none(w)
}

func (a *Server) remove(ctx context.Context, s *access.Session, operation, kind, id string) error {
	return a.Store.Edit(ctx, s.Actor(), operation, kind, id, func(now json.RawMessage) (any, error) {
		if now == nil {
			return nil, store.ErrNotFound
		}
		return nil, nil
	})
}

func (a *Server) listTokens(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	tokens, err := a.Store.Tokens(r.Context())
	if err != nil {
		return err
	}
	type public struct {
		ID         string     `json:"id"`
		Name       string     `json:"name"`
		UserID     string     `json:"user_id"`
		Role       string     `json:"role"`
		Agent      bool       `json:"agent"`
		CreatedAt  time.Time  `json:"created_at"`
		LastUsedAt *time.Time `json:"last_used_at"`
	}
	list := make([]public, len(tokens))
	for i, t := range tokens {
		list[i] = public{t.ID, t.Name, t.UserID, t.Role, t.Agent, t.CreatedAt, t.UsedAt}
	}
	return reply(w, 200, list)
}

func (a *Server) createToken(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var in struct{ Name, Role, Password string }
	if err := read(r, &in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Name) == "" {
		return &model.Invalid{Code: "invalid", Field: "name", Message: "a token needs a name"}
	}
	// This token does not end by itself. A phone that somebody found must not make one. Root on this PC may.
	if r.Context().Value(localKey{}) == nil {
		if s.User.PasswordHash != "" && in.Password == "" {
			return &model.Invalid{Code: "password_needed", Field: "password", Message: "making a token needs the password of the user"}
		}
		if err := a.Access.Knows(r.Context(), address(r), s.User, in.Password); err != nil {
			return err
		}
	}
	secret, made, err := a.Access.NewToken(r.Context(), s.User, strings.TrimSpace(in.Name), in.Role, true)
	if err != nil {
		return err
	}
	return a.token(w, 201, secret, made)
}

func (a *Server) deleteToken(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	id := r.PathValue("id")
	tok, tokErr := a.Store.TokenByID(r.Context(), id)
	if err := a.Store.DeleteToken(r.Context(), id); err != nil {
		return err
	}
	if tokErr == nil && a.Alerts != nil {
		if _, err := a.Store.Presence(r.Context(), tok.UserID); errors.Is(err, store.ErrNotFound) {
			a.Alerts.OnPresenceDelete(tok.UserID)
		}
	}
	return none(w)
}

// --- cameras

type publicCamera struct {
	model.Camera
	Password *struct{}       `json:"password,omitempty"` // hides the one of Camera
	Status   model.Status    `json:"status"`
	Can      map[string]bool `json:"can"`
}

func (a *Server) camera(c model.Camera, s *access.Session) publicCamera {
	if !s.Can("admin") { // addresses and login names are for admins
		c.Username, c.OnvifURL, c.Main.URL = "", nil, ""
		if c.Sub != nil {
			c.Sub = &model.Stream{}
		}
	}
	return publicCamera{Camera: c, Status: a.Cameras.Status(c.ID), Can: map[string]bool{"audio": c.Audio}}
}

func (a *Server) listCameras(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	all, err := store.List[model.Camera](r.Context(), a.Store, store.Cameras)
	if err != nil {
		return err
	}
	list := []publicCamera{}
	for _, c := range all {
		if s.Sees(c.ID) {
			list = append(list, a.camera(c, s))
		}
	}
	return reply(w, 200, list)
}

func (a *Server) getCamera(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	var c model.Camera
	id := r.PathValue("id")
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	if err := a.Store.Get(r.Context(), store.Cameras, id, &c); err != nil {
		return err
	}
	return reply(w, 200, a.camera(c, s))
}

type checkedCamera struct{ model.Camera }

func (c *checkedCamera) Check() error { return c.Camera.Check(store.NewID) }

func (a *Server) createCamera(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := store.NewID()
	c, err := create(a, r, s, "createCamera", store.Cameras, id, checkedCamera{model.NewCamera(id)})
	if err != nil {
		return err
	}
	return reply(w, 201, a.camera(c.Camera, s))
}

func (a *Server) updateCamera(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	c, err := update[checkedCamera](a, r, s, "updateCamera", store.Cameras)
	if err != nil {
		return err
	}
	return reply(w, 200, a.camera(c.Camera, s))
}

func (a *Server) deleteCamera(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	if err := a.remove(r.Context(), s, "deleteCamera", store.Cameras, id); err != nil {
		return err
	}
	if err := a.Store.ForgetCameraMutes(r.Context(), id); err != nil {
		return err
	}
	if err := a.changed(r.Context(), store.Cameras, id); err != nil {
		return err
	}
	if r.URL.Query().Get("recordings") == "true" {
		if err := errors.Join(a.Cameras.DeleteRecordings(r.Context(), id), a.Strips.Remove(id)); err != nil {
			return err
		}
	}
	return none(w)
}

func (a *Server) orderCameras(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	var ids []string
	if err := read(r, &ids); err != nil {
		return err
	}
	if err := a.Store.Order(r.Context(), store.Cameras, ids); err != nil {
		return err
	}
	a.Events.Send("settings.changed", "", map[string]string{"kind": store.Cameras})
	return none(w)
}

// --- recordings

func timeRange(r *http.Request) (from, to time.Time, err error) {
	q := r.URL.Query()
	from, err1 := time.Parse(time.RFC3339, q.Get("from"))
	to, err2 := time.Parse(time.RFC3339, q.Get("to"))
	if err1 != nil || err2 != nil || !from.Before(to) {
		return from, to, &model.Invalid{Code: "invalid", Field: "from", Message: "from and to are times such as 2027-01-01T12:00:00Z, and from is earlier"}
	}
	if to.Sub(from) > 32*24*time.Hour {
		return from, to, &model.Invalid{Code: "range_too_long", Field: "to", Message: "ask for a month or less"}
	}
	return from, to, nil
}

type jsonRange struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (a *Server) getTimeline(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	from, to, err := timeRange(r)
	if err != nil {
		return err
	}
	all, err := store.List[model.Camera](r.Context(), a.Store, store.Cameras)
	if err != nil {
		return err
	}
	wanted := r.URL.Query()["camera"]
	ids := []string{} // each camera once: the answer is made in memory
	for _, c := range all {
		if len(wanted) == 0 || slices.Contains(wanted, c.ID) {
			ids = append(ids, c.ID)
		}
	}
	type short struct {
		ID    string     `json:"id"`
		Label string     `json:"label"`
		From  time.Time  `json:"from"`
		To    *time.Time `json:"to"`
	}
	type entry struct {
		CameraID string      `json:"camera_id"`
		Recorded []jsonRange `json:"recorded"`
		Motion   []jsonRange `json:"motion"`
		Events   []short     `json:"events"`
	}
	list := []entry{}
	for _, id := range ids {
		if !s.Sees(id) {
			continue
		}
		ranges, err := a.Cameras.Recorded(r.Context(), id, from, to)
		if err != nil {
			return err
		}
		e := entry{CameraID: id, Recorded: []jsonRange{}, Motion: []jsonRange{}, Events: []short{}}
		for _, one := range ranges {
			e.Recorded = append(e.Recorded, jsonRange(one))
		}
		moves, err := a.Store.Motion(r.Context(), id, from, to)
		if err != nil {
			return err
		}
		for _, one := range moves {
			e.Motion = append(e.Motion, jsonRange(one))
		}
		events, err := a.Store.Events(r.Context(), store.EventFilter{CameraIDs: []string{id}, From: from, To: to, Limit: 5000})
		if err != nil {
			return err
		}
		for _, one := range slices.Backward(events) { // from left to right
			e.Events = append(e.Events, short{one.ID, one.Label, one.StartedAt, one.EndedAt})
		}
		list = append(list, e)
	}
	return reply(w, 200, list)
}

func (a *Server) playRecording(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	if !s.Sees(id) {
		return store.ErrNotFound
	}
	from, to, err := timeRange(r)
	if err != nil {
		return err
	}
	if to.Sub(from) > 25*time.Hour {
		return &model.Invalid{Code: "range_too_long", Field: "to", Message: "play a day or less at once"}
	}
	segments, err := a.Cameras.Segments(r.Context(), id, from, to)
	if err != nil {
		return err
	}
	query := ""
	if token := r.URL.Query().Get("access_token"); token != "" {
		query = "?" + url.Values{"access_token": {token}}.Encode()
	}
	var list bytes.Buffer
	count, err := record.Playlist(&list, segments, from, to, func(seg record.Segment) string {
		return "file/" + strconv.FormatInt(seg.Start.UnixMilli(), 10) + query
	})
	if err != nil {
		return err
	}
	if count == 0 {
		return fail(http.StatusNotFound, "no_recording", "there is no recording at this time")
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	_, err = w.Write(list.Bytes())
	return err
}

func (a *Server) recordingFile(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id := r.PathValue("id")
	ms, err := strconv.ParseInt(r.PathValue("start"), 10, 64)
	if err != nil || !s.Sees(id) {
		return store.ErrNotFound
	}
	start := time.UnixMilli(ms)
	segments, err := a.Cameras.Segments(r.Context(), id, start, start.Add(time.Millisecond))
	if err != nil {
		return err
	}
	var found *record.Segment
	for i := range segments {
		if segments[i].Start.UnixMilli() == ms {
			found = &segments[i]
		}
	}
	if found == nil {
		return store.ErrNotFound
	}
	file, err := a.Cameras.File(r.Context(), *found) // the path comes from the index, not from the request
	if err != nil {
		return store.ErrNotFound
	}
	defer file.Close()
	w.Header().Set("Content-Type", "video/mp4")
	if time.Since(found.End) > time.Minute { // the newest file still grows
		w.Header().Set("Cache-Control", "private, max-age=3600")
	}
	http.ServeContent(w, r, "", found.End, file)
	return nil
}

// --- history

// hide removes secrets from an object before somebody sees it.
func hide(data json.RawMessage) any {
	var v map[string]any
	if data == nil || json.Unmarshal(data, &v) != nil {
		return nil
	}
	hideIn(v)
	return v
}

func hideIn(v map[string]any) {
	for key, value := range v {
		switch key {
		case "password", "password_hash", "tunnel_token", "key", "latitude", "longitude":
			v[key] = "(hidden)"
		default:
			if inner, ok := value.(map[string]any); ok {
				hideIn(inner)
			}
		}
	}
}

func (a *Server) listChanges(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	cursor, _ := strconv.ParseInt(r.URL.Query().Get("cursor"), 10, 64)
	changes, err := a.Store.Changes(r.Context(), cursor, 50)
	if err != nil {
		return err
	}
	type public struct {
		ID        string    `json:"id"`
		At        time.Time `json:"at"`
		By        string    `json:"by"`
		ByAgent   bool      `json:"by_agent"`
		Operation string    `json:"operation"`
		TargetID  string    `json:"target_id"`
		Before    any       `json:"before"`
		After     any       `json:"after"`
		CanUndo   bool      `json:"can_undo"`
	}
	list := []public{}
	for _, c := range changes {
		before, after := hide(c.Before), hide(c.After)
		canUndo := c.Kind != store.Users
		if c.Kind == store.Notifications && c.Target != s.User.ID {
			before, after, canUndo = nil, nil, false
		}
		list = append(list, public{strconv.FormatInt(c.ID, 10), c.At, c.Actor.Name, c.Actor.Agent, c.Operation, c.Target,
			before, after, canUndo})
	}
	var next *string
	if len(changes) == 50 {
		id := strconv.FormatInt(changes[49].ID, 10)
		next = &id
	}
	return reply(w, 200, map[string]any{"changes": list, "next": next})
}

func (a *Server) undoChange(w http.ResponseWriter, r *http.Request, s *access.Session) error {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return store.ErrNotFound
	}
	kind, target, err := a.Store.ChangeInfo(r.Context(), id)
	if err != nil {
		return err
	}
	if kind == store.Users { // it could bring back an old password or a deleted person
		return fail(http.StatusConflict, "cannot_undo", "changes of users cannot be undone")
	}
	if kind == store.Notifications && target != s.User.ID {
		return fail(http.StatusConflict, "cannot_undo", "changes of another user's notifications cannot be undone")
	}
	c, err := a.Store.Undo(r.Context(), s.Actor(), id)
	if err != nil {
		return err
	}
	if c.Kind != store.Notifications {
		if err := a.changed(r.Context(), c.Kind, c.Target); err != nil {
			return err
		}
	}
	return none(w)
}
