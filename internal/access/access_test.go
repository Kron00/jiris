package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

func open(t *testing.T) (*Access, *store.Store, *time.Time) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "jiris.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a, now := New(db), time.Now()
	a.now = func() time.Time { return now }
	return a, db, &now
}

func addUser(t *testing.T, db *store.Store, u model.User) model.User {
	t.Helper()
	u.ID = store.NewID()
	if err := db.Create(t.Context(), store.Actor{Name: "test"}, "createUser", store.Users, u.ID, u); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestTheCodeOfTheStickWorksOnce(t *testing.T) {
	a, _, _ := open(t)
	ctx := context.Background()
	if err := a.First(ctx, "ABCD-EFGH-JKLM-NPQR"); err != nil {
		t.Fatal(err)
	}
	secret, s, err := a.UseCode(ctx, "192.0.2.1", " abcd-efgh-jklm-npqr ", "phone")
	if err != nil || s.User.Username != "owner" || s.Role != "admin" {
		t.Fatal(s, err)
	}
	if again, err := a.Check(ctx, secret); err != nil || again.User.ID != s.User.ID {
		t.Fatal(again, err)
	}
	if _, _, err := a.UseCode(ctx, "192.0.2.1", "ABCD-EFGH-JKLM-NPQR", "phone"); !errors.Is(err, ErrWrong) {
		t.Fatal("the code worked twice", err)
	}
	// After a restart the same code must not make another owner.
	if err := a.First(ctx, "ABCD-EFGH-JKLM-NPQR"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.UseCode(ctx, "192.0.2.1", "ABCD-EFGH-JKLM-NPQR", "phone"); !errors.Is(err, ErrWrong) {
		t.Fatal("the code came back after a restart", err)
	}
}

func TestACodeExpires(t *testing.T) {
	a, db, now := open(t)
	u := addUser(t, db, model.User{Username: "sam", Role: "viewer"})
	code, _, err := a.NewCode(t.Context(), u.ID, "", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(11 * time.Minute)
	if _, _, err := a.UseCode(t.Context(), "192.0.2.1", code, "phone"); !errors.Is(err, ErrWrong) {
		t.Fatal(err)
	}
}

func TestWrongPasswordsHaveToWait(t *testing.T) {
	a, db, now := open(t)
	ctx := t.Context()
	addUser(t, db, model.User{Username: "Sam", Role: "viewer", PasswordHash: HashPassword("correct horse")})
	if _, s, err := a.Login(ctx, "192.0.2.1", "sam", "correct horse", "phone"); err != nil || s.Role != "viewer" {
		t.Fatal(s, err)
	}
	for range 5 {
		if _, _, err := a.Login(ctx, "192.0.2.1", "sam", "wrong", "phone"); !errors.Is(err, ErrWrong) {
			t.Fatal(err)
		}
	}
	if _, _, err := a.Login(ctx, "192.0.2.1", "SAM", "correct horse", "phone"); !errors.Is(err, ErrTooMany) {
		t.Fatal(err)
	}
	// Sam is somewhere else, and the stranger cannot keep them out.
	if _, _, err := a.Login(ctx, "192.0.2.2", "sam", "correct horse", "phone"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(5 * time.Second)
	if _, _, err := a.Login(ctx, "192.0.2.1", "sam", "correct horse", "phone"); err != nil {
		t.Fatal(err)
	}
}

// Somebody tries passwords from very many addresses at once.
func TestManyAddressesAreSlowedButTheFamilyGetsIn(t *testing.T) {
	a, db, now := open(t)
	ctx := t.Context()
	addUser(t, db, model.User{Username: "sam", Role: "viewer", PasswordHash: HashPassword("correct horse")})
	if _, _, err := a.Login(ctx, "tunnel 192.0.2.1", "sam", "correct horse", "phone"); err != nil {
		t.Fatal(err)
	}
	a.strangeSince = *now
	checked := 0
	for i := range 40 {
		_, _, err := a.Login(ctx, fmt.Sprintf("tunnel 198.51.100.%d", i), "sam", "wrong", "phone")
		if errors.Is(err, ErrWrong) {
			checked++
		} else if !errors.Is(err, ErrTooMany) {
			t.Fatal(err)
		}
	}
	if checked != strangeTries {
		t.Fatal("passwords checked:", checked)
	}
	if _, _, err := a.Login(ctx, "tunnel 192.0.2.1", "sam", "correct horse", "tablet"); err != nil {
		t.Fatal("the family is locked out", err)
	}
	*now = now.Add(2 * time.Minute)
	if _, _, err := a.Login(ctx, "tunnel 203.0.113.9", "sam", "correct horse", "tablet"); err != nil {
		t.Fatal(err)
	}
	// One customer has a whole IPv6 network.
	if wide("tunnel 2001:db8:0:1::5") != wide("tunnel 2001:db8:0:1:9::1") || wide("2001:db8::1") == wide("tunnel 2001:db8::1") {
		t.Fatal(wide("tunnel 2001:db8:0:1::5"))
	}
}

func TestAUserWithoutPasswordCannotLogIn(t *testing.T) {
	a, db, _ := open(t)
	addUser(t, db, model.User{Username: "sam", Role: "admin"})
	for _, password := range []string{"", "x"} {
		if _, _, err := a.Login(t.Context(), "192.0.2.1", "sam", password, "phone"); !errors.Is(err, ErrWrong) {
			t.Fatal(err)
		}
	}
}

func TestATokenNeverHasMoreThanItsUser(t *testing.T) {
	a, db, _ := open(t)
	ctx := t.Context()
	u := addUser(t, db, model.User{Username: "sam", Role: "admin"})
	if _, _, err := a.NewToken(ctx, model.User{ID: u.ID, Role: "viewer"}, "x", "admin", true); !errors.Is(err, model.ErrForbidden) {
		t.Fatal(err)
	}
	secret, _, err := a.NewToken(ctx, u, "helper", "admin", true)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Edit(ctx, store.Actor{}, "updateUser", store.Users, u.ID, func(json.RawMessage) (any, error) { u.Role = "viewer"; return u, nil })
	if err != nil {
		t.Fatal(err)
	}
	if s, err := a.Check(ctx, secret); err != nil || s.Can("operator") || s.Name != "helper" {
		t.Fatal("the token kept the old role", s, err)
	}
	if err := db.SignOut(ctx, u.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Check(ctx, secret); !errors.Is(err, ErrWrong) {
		t.Fatal("a deleted token still works", err)
	}
}

// Tries that come at the same moment must not all get through before the first one is counted.
func TestParallelGuessesCountToo(t *testing.T) {
	a, db, _ := open(t)
	addUser(t, db, model.User{Username: "sam", Role: "admin", PasswordHash: HashPassword("correct horse")})
	var wait sync.WaitGroup
	var checked atomic.Int32
	for i := range 100 {
		wait.Go(func() {
			password := "wrong"
			if i > 90 {
				password = "correct horse"
			}
			_, _, err := a.Login(t.Context(), "tunnel 198.51.100.7", "sam", password, "phone")
			if !errors.Is(err, ErrTooMany) {
				checked.Add(1)
			}
		})
	}
	wait.Wait()
	if n := checked.Load(); n > 10 { // 5, and 5 more if one of them was the right one
		t.Fatal("passwords checked:", n)
	}
}

func TestPictureTokenScopeAndConcurrentCache(t *testing.T) {
	a, db, now := open(t)
	ctx := t.Context()
	u := addUser(t, db, model.User{Username: "sam", Role: "admin"})
	_, s, err := a.NewToken(ctx, u, "phone", "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			eventID := fmt.Sprintf("evt%d", i)
			tok, err := a.PictureToken(ctx, s, eventID)
			if err != nil {
				t.Errorf("PictureToken: %v", err)
				return
			}
			got, err := a.CheckMedia(ctx, tok, eventID)
			if err != nil || got.Role != "viewer" || got.TokenID != s.TokenID {
				t.Errorf("CheckMedia(%s): %v %v", eventID, got, err)
				return
			}
			if _, err := a.CheckMedia(ctx, tok, "other"); !errors.Is(err, ErrWrong) {
				t.Errorf("token opened another event: %v", err)
			}
			if _, err := a.CheckMedia(ctx, tok, ""); !errors.Is(err, ErrWrong) {
				t.Errorf("picture token opened non-picture media: %v", err)
			}
		})
	}
	wg.Wait()

	tok, err := a.PictureToken(ctx, s, "evt-exp")
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(pictureLife + time.Second)
	if _, err := a.CheckMedia(ctx, tok, "evt-exp"); !errors.Is(err, ErrWrong) {
		t.Fatalf("expired picture token accepted: %v", err)
	}
}
