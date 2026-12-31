// Package access signs people, phones and agents in.
package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
	"golang.org/x/crypto/argon2"
)

var (
	ErrWrong   = errors.New("wrong name, password or code")
	ErrTooMany = errors.New("too many wrong tries")
)

// Access checks passwords, codes and tokens.
type Access struct {
	store *store.Store
	mutex sync.Mutex
	wrong map[string]*tries
	// One password check needs 64 MB, so strangers must not start many at once.
	checks chan struct{}
	now    func() time.Time
}

type tries struct {
	count int
	until time.Time
}

func New(s *store.Store) *Access {
	return &Access{store: s, wrong: map[string]*tries{}, checks: make(chan struct{}, 2), now: time.Now}
}

// Session is who makes a request.
type Session struct {
	TokenID string
	User    model.User
	Role    string // of the token, never more than the role of the user
	Agent   bool
	Name    string
}

// Can says if the session has at least this role.
func (s *Session) Can(role string) bool { return model.Roles[s.Role] >= model.Roles[role] }

// Sees says if the session may see this camera.
func (s *Session) Sees(cameraID string) bool {
	if s.User.CameraIDs == nil {
		return true
	}
	for _, id := range s.User.CameraIDs {
		if id == cameraID {
			return true
		}
	}
	return false
}

func (s *Session) Actor() store.Actor { return store.Actor{Name: s.Name, Agent: s.Agent} }

// HashPassword makes the form of a password that the store keeps.
func HashPassword(password string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	return "argon2id$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(derive(password, salt))
}

func derive(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
}

func passwordFits(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 3 || parts[0] != "argon2id" {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[1])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[2])
	return err1 == nil && err2 == nil && subtle.ConstantTimeCompare(derive(password, salt), want) == 1
}

// A user that does not exist takes as long as a wrong password.
var nobody = HashPassword(rand.Text())

// wait says if somebody has to wait. Five tries are free, then the wait doubles up to 15 minutes.
func (a *Access) wait(keys []string) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	for _, key := range keys {
		if t := a.wrong[key]; t != nil && a.now().Before(t.until) {
			return ErrTooMany
		}
	}
	return nil
}

func (a *Access) failed(keys []string) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if len(a.wrong) > 10_000 {
		for key, t := range a.wrong {
			if a.now().Sub(t.until) > time.Hour {
				delete(a.wrong, key)
			}
		}
	}
	for _, key := range keys {
		t := a.wrong[key]
		if t == nil || a.now().Sub(t.until) > time.Hour && !t.until.IsZero() {
			t = &tries{}
			a.wrong[key] = t
		}
		if t.count++; t.count >= 5 {
			t.until = a.now().Add(min(time.Second<<min(t.count-3, 10), 15*time.Minute))
		}
	}
}

func (a *Access) worked(keys []string) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	for _, key := range keys {
		delete(a.wrong, key)
	}
}

// Login checks a name and a password and makes a token for the phone.
func (a *Access) Login(ctx context.Context, address, username, password, device string) (string, *Session, error) {
	keys := []string{"address " + address, "user " + strings.ToLower(username)}
	if err := a.wait(keys); err != nil {
		return "", nil, err
	}
	users, err := store.List[model.User](ctx, a.store, store.Users)
	if err != nil {
		return "", nil, err
	}
	var user model.User
	hash := nobody
	for _, u := range users {
		if strings.EqualFold(u.Username, username) && u.PasswordHash != "" {
			user, hash = u, u.PasswordHash
		}
	}
	select {
	case a.checks <- struct{}{}:
	case <-ctx.Done():
		return "", nil, ctx.Err()
	}
	fits := passwordFits(hash, password)
	<-a.checks
	if !fits || user.ID == "" {
		a.failed(keys)
		return "", nil, ErrWrong
	}
	a.worked(keys)
	return a.NewToken(ctx, user, device, user.Role, false)
}

// Hash is the form of a token or a code that the store keeps.
func hash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// NewToken makes a token. The secret exists only in the answer.
func (a *Access) NewToken(ctx context.Context, user model.User, name, role string, agent bool) (string, *Session, error) {
	if model.Roles[role] == 0 || model.Roles[role] > model.Roles[user.Role] {
		return "", nil, model.ErrForbidden
	}
	id, secret := store.NewID(), "jiris_"+rand.Text()+rand.Text()
	err := a.store.AddToken(ctx, store.Token{ID: id, UserID: user.ID, Name: name, Role: role, Agent: agent, CreatedAt: a.now()}, hash(secret))
	return secret, &Session{TokenID: id, User: user, Role: role, Agent: agent, Name: sessionName(user, name, agent)}, err
}

func sessionName(user model.User, token string, agent bool) string {
	if agent {
		return token
	}
	return user.Username
}

// Check finds the session of a token.
func (a *Access) Check(ctx context.Context, secret string) (*Session, error) {
	token, err := a.store.TokenByHash(ctx, hash(secret), a.now())
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrWrong
	}
	if err != nil {
		return nil, err
	}
	var user model.User
	if err := a.store.Get(ctx, store.Users, token.UserID, &user); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrWrong
		}
		return nil, err
	}
	role := token.Role
	if model.Roles[user.Role] < model.Roles[role] {
		role = user.Role
	}
	return &Session{TokenID: token.ID, User: user, Role: role, Agent: token.Agent, Name: sessionName(user, token.Name, token.Agent)}, nil
}

// NewCode makes a pairing code for a user.
func (a *Access) NewCode(ctx context.Context, userID string, valid time.Duration) (string, time.Time, error) {
	text := rand.Text()
	code := fmt.Sprintf("%s-%s-%s-%s", text[:4], text[4:8], text[8:12], text[12:16])
	until := a.now().Add(valid)
	return code, until, a.store.AddCode(ctx, hash(code), userID, until)
}

// UseCode trades a code for a token. A code works once.
func (a *Access) UseCode(ctx context.Context, address, code, device string) (string, *Session, error) {
	keys := []string{"address " + address}
	if err := a.wait(keys); err != nil {
		return "", nil, err
	}
	userID, err := a.store.TakeCode(ctx, hash(strings.ToUpper(strings.TrimSpace(code))), a.now())
	if errors.Is(err, store.ErrNotFound) {
		a.failed(keys)
		return "", nil, ErrWrong
	}
	if err != nil {
		return "", nil, err
	}
	var user model.User
	if err := a.store.Get(ctx, store.Users, userID, &user); err != nil {
		return "", nil, ErrWrong
	}
	a.worked(keys)
	return a.NewToken(ctx, user, device, user.Role, false)
}

// First makes the owner and accepts the code of the stick, on a PC that has no user yet.
func (a *Access) First(ctx context.Context, code string) error {
	users, err := store.List[model.User](ctx, a.store, store.Users)
	if err != nil || len(users) > 0 || code == "" {
		return err
	}
	owner := model.User{ID: store.NewID(), Username: "owner", Role: "admin"}
	if err := a.store.Create(ctx, store.Actor{Name: "installer"}, "createUser", store.Users, owner.ID, owner); err != nil {
		return err
	}
	// The PC can wait in a box for a long time before somebody turns it on.
	return a.store.AddCode(ctx, hash(strings.ToUpper(strings.TrimSpace(code))), owner.ID, a.now().AddDate(1, 0, 0))
}

// Confirm checks the password of somebody who is signed in, with the same limits as a login.
func (a *Access) Confirm(ctx context.Context, address string, user model.User, password string) error {
	keys := []string{"address " + address, "user " + strings.ToLower(user.Username)}
	if err := a.wait(keys); err != nil {
		return err
	}
	select {
	case a.checks <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	fits := passwordFits(user.PasswordHash, password)
	<-a.checks
	if !fits {
		a.failed(keys)
		return ErrWrong
	}
	a.worked(keys)
	return nil
}
