// Package access signs people, phones and agents in.
package access

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	// Addresses that somebody signed in from, and the wrong tries of all others in this minute.
	known        map[string]time.Time
	strange      int
	strangeSince time.Time
	// One password check needs 64 MB, so strangers must not start many at once.
	checks   chan struct{}
	now      func() time.Time
	mediaKey atomic.Pointer[[]byte]
}

type tries struct {
	count int
	until time.Time
}

func New(s *store.Store) *Access {
	return &Access{store: s, wrong: map[string]*tries{}, known: map[string]time.Time{}, checks: make(chan struct{}, 2), now: time.Now}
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

// keys are what wrong tries count for. A name counts only together with the address: otherwise a
// stranger who knows a name could keep that person out with wrong passwords. Many addresses at
// once are slowed by the total of all wrong tries, which never stops an address that got in before.
func (a *Access) keys(address, username string) []string {
	keys := []string{"address " + wide(address)}
	if username != "" {
		keys = append(keys, "user "+strings.ToLower(username)+" from "+wide(address))
	}
	return keys
}

// wide is the network of an IPv6 address, because one customer has very many addresses.
func wide(address string) string {
	way, text, ok := strings.Cut(address, " ")
	if !ok {
		way, text = "", address
	}
	if ip, err := netip.ParseAddr(text); err == nil && ip.Is6() && !ip.Is4In6() {
		if network, err := ip.Prefix(56); err == nil {
			text = network.String()
		}
	}
	return way + " " + text
}

const (
	strangeTries = 30 // wrong tries from all new addresses together
	strangeTime  = time.Minute
	knownTime    = 90 * 24 * time.Hour
)

// begin counts a try as wrong before anybody looks at the password, and says if it has to wait. Counting
// afterwards would let tries that come at the same moment all through. Five tries are free, then the
// wait doubles up to 15 minutes. A guess at a password by a new address also waits when many others
// try passwords right now.
func (a *Access) begin(keys []string, address string, guess bool) error {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	now := a.now()
	for _, key := range keys {
		if t := a.wrong[key]; t != nil && now.Before(t.until) {
			return ErrTooMany
		}
	}
	if guess && a.stranger(address) {
		if now.Sub(a.strangeSince) > strangeTime {
			a.strangeSince, a.strange = now, 0
		}
		if a.strange >= strangeTries {
			return ErrTooMany
		}
		a.strange++
	}
	if len(a.wrong) > 10_000 {
		for key, t := range a.wrong {
			if now.Sub(t.until) > time.Hour {
				delete(a.wrong, key)
			}
		}
	}
	for _, key := range keys {
		t := a.wrong[key]
		if t == nil || now.Sub(t.until) > time.Hour && !t.until.IsZero() {
			t = &tries{}
			a.wrong[key] = t
		}
		if t.count++; t.count >= 5 {
			t.until = now.Add(min(time.Second<<min(t.count-3, 10), 15*time.Minute))
		}
	}
	return nil
}

// stranger says if nobody signed in from this address lately. The mutex is locked.
func (a *Access) stranger(address string) bool {
	at, ok := a.known[wide(address)]
	return !ok || a.now().Sub(at) >= knownTime
}

// Seen remembers the address of a phone that is signed in. When many strangers try passwords, somebody
// at home can then still sign in.
func (a *Access) Seen(address string) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	if len(a.known) > 1000 {
		clear(a.known)
	}
	a.known[wide(address)] = a.now()
}

// worked takes back what begin counted, and remembers the address.
func (a *Access) worked(keys []string, address string, guess bool) {
	a.mutex.Lock()
	defer a.mutex.Unlock()
	for _, key := range keys {
		delete(a.wrong, key)
	}
	if guess && a.stranger(address) {
		a.strange = max(a.strange-1, 0)
	}
	if len(a.known) > 1000 {
		clear(a.known)
	}
	a.known[wide(address)] = a.now()
}

// slowly runs work that needs much memory, for two at a time.
func (a *Access) slowly(ctx context.Context, work func()) error {
	select {
	case a.checks <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-a.checks }()
	work()
	return nil
}

// Login checks a name and a password and makes a token for the phone.
func (a *Access) Login(ctx context.Context, address, username, password, device string) (string, *Session, error) {
	keys := a.keys(address, username)
	if err := a.begin(keys, address, true); err != nil {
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
	fits := false
	if err := a.slowly(ctx, func() { fits = passwordFits(hash, password) }); err != nil {
		return "", nil, err
	}
	if !fits || user.ID == "" {
		return "", nil, ErrWrong
	}
	a.worked(keys, address, true)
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
	return a.session(ctx, token)
}

func (a *Access) session(ctx context.Context, token store.Token) (*Session, error) {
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

// ByID finds the session of a token that was checked before, for something that goes on for a long time.
func (a *Access) ByID(ctx context.Context, id string) (*Session, error) {
	token, err := a.store.TokenByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrWrong
	}
	if err != nil {
		return nil, err
	}
	return a.session(ctx, token)
}

// Local is the session of somebody who has root on the box. They could read the database too.
func (a *Access) Local(ctx context.Context) (*Session, error) {
	users, err := store.List[model.User](ctx, a.store, store.Users)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		if u.Role == "admin" {
			return &Session{User: u, Role: "admin", Agent: true, Name: "console"}, nil
		}
	}
	return nil, ErrWrong
}

const (
	mediaLife   = 12 * time.Hour
	pictureLife = time.Hour // as long as Apple keeps a notification for a phone that is off
)

// MediaToken makes a token for addresses of video. Addresses end up in logs, so it can only watch,
// and it ends soon, or when the token behind it is deleted.
func (a *Access) MediaToken(ctx context.Context, s *Session) (string, time.Time, error) {
	return a.mediaToken(ctx, s.TokenID, "", mediaLife)
}

// PictureToken opens the picture of one event and nothing else. It is for notifications, which go
// through Apple.
func (a *Access) PictureToken(ctx context.Context, s *Session, event string) (string, error) {
	token, _, err := a.mediaToken(ctx, s.TokenID, "."+event, pictureLife)
	return token, err
}

func (a *Access) mediaToken(ctx context.Context, id, only string, life time.Duration) (string, time.Time, error) {
	until := a.now().Add(life)
	text := id + "." + strconv.FormatInt(until.Unix(), 36) + only
	seal, err := a.seal(ctx, text)
	return text + "." + seal, until, err
}

func (a *Access) seal(ctx context.Context, text string) (string, error) {
	key, err := a.mediaSecret(ctx)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(text))
	var sum [sha256.Size]byte
	return base64.RawURLEncoding.EncodeToString(mac.Sum(sum[:0])), nil
}

// mediaSecret caches the box's immutable HMAC signing key for media and picture tokens so
// generating and verifying notification picture tokens does not hit SQLite on every alert.
func (a *Access) mediaSecret(ctx context.Context) ([]byte, error) {
	if key := a.mediaKey.Load(); key != nil {
		return *key, nil
	}
	key, err := a.store.Secret(ctx, "media")
	if err != nil {
		return nil, err
	}
	copied := append([]byte(nil), key...)
	a.mediaKey.Store(&copied)
	return copied, nil
}

// CheckMedia finds the session of a media token. It never has more than the role viewer. picture is the
// event whose picture somebody asks for, or "" for anything else.
func (a *Access) CheckMedia(ctx context.Context, secret, picture string) (*Session, error) {
	cut := strings.LastIndexByte(secret, '.')
	if cut < 0 {
		return nil, ErrWrong
	}
	text, given := secret[:cut], secret[cut+1:]
	want, err := a.seal(ctx, text)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal([]byte(want), []byte(given)) {
		return nil, ErrWrong
	}
	id, end, _ := strings.Cut(text, ".")
	end, only, limited := strings.Cut(end, ".")
	if limited && (picture == "" || only != picture) {
		return nil, ErrWrong
	}
	until, err := strconv.ParseInt(end, 36, 64)
	if err != nil || a.now().Unix() > until {
		return nil, ErrWrong
	}
	s, err := a.ByID(ctx, id)
	if err == nil {
		s.Role = "viewer"
	}
	return s, err
}

// NewCode makes a pairing code for a user. It ends with the token that asked for it.
func (a *Access) NewCode(ctx context.Context, userID, madeBy string, valid time.Duration) (string, time.Time, error) {
	text := rand.Text()
	code := fmt.Sprintf("%s-%s-%s-%s", text[:4], text[4:8], text[8:12], text[12:16])
	until := a.now().Add(valid)
	return code, until, a.store.AddCode(ctx, hash(code), userID, madeBy, until)
}

// UseCode trades a code for a token. A code works once.
func (a *Access) UseCode(ctx context.Context, address, code, device string) (string, *Session, error) {
	// Codes have 80 random bits. Nobody can guess one, so the total of all others does not count.
	keys := a.keys(address, "")
	if err := a.begin(keys, address, false); err != nil {
		return "", nil, err
	}
	userID, err := a.store.TakeCode(ctx, hash(strings.ToUpper(strings.TrimSpace(code))), a.now())
	if errors.Is(err, store.ErrNotFound) {
		return "", nil, ErrWrong
	}
	if err != nil {
		return "", nil, err
	}
	var user model.User
	if err := a.store.Get(ctx, store.Users, userID, &user); err != nil {
		return "", nil, ErrWrong
	}
	a.worked(keys, address, false)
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
	return a.store.AddCode(ctx, hash(strings.ToUpper(strings.TrimSpace(code))), owner.ID, "", a.now().AddDate(1, 0, 0))
}

// SetPassword makes the form of a new password that the store keeps. Somebody who has one already must
// know it.
func (a *Access) SetPassword(ctx context.Context, address string, user model.User, current, password string) (made string, err error) {
	if err := a.Knows(ctx, address, user, current); err != nil {
		return "", err
	}
	err = a.slowly(ctx, func() { made = HashPassword(password) })
	return made, err
}

// Knows asks for the password of somebody who is signed in, before something that a lost phone must not
// do. It has the same limits as a login, and one more for the user: a thief can have many addresses. Who
// has no password yet knows it.
func (a *Access) Knows(ctx context.Context, address string, user model.User, password string) error {
	if user.PasswordHash == "" {
		return nil
	}
	keys := append(a.keys(address, user.Username), "password of "+user.ID)
	if err := a.begin(keys, address, false); err != nil {
		return err
	}
	fits := false
	if err := a.slowly(ctx, func() { fits = passwordFits(user.PasswordHash, password) }); err != nil {
		return err
	}
	if !fits {
		return ErrWrong
	}
	a.worked(keys, address, false)
	return nil
}
