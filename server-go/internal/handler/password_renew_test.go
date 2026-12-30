package handler

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

func (s *mockUserStore) RenewPasswordHash(_ context.Context, userID, was, renewed string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.users[userID]; u != nil && u.PasswordHash == was {
		u.PasswordHash = renewed
	}
	return nil
}

// renewStore is the user store with the write of a renewed hash under the test's control.
type renewStore struct {
	*mockUserStore
	mu     sync.Mutex
	writes int
	fail   error
	hang   bool
}

func (s *renewStore) FindUserByUsername(ctx context.Context, username string) (*domain.User, error) {
	found, err := s.mockUserStore.FindUserByUsername(ctx, username)
	if found == nil || err != nil {
		return found, err
	}
	s.mockUserStore.mu.Lock()
	defer s.mockUserStore.mu.Unlock()
	read := *found
	return &read, nil
}

func (s *renewStore) RenewPasswordHash(ctx context.Context, userID, was, renewed string) error {
	s.mu.Lock()
	s.writes++
	s.mu.Unlock()
	if s.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if s.fail != nil {
		return s.fail
	}
	return s.mockUserStore.RenewPasswordHash(ctx, userID, was, renewed)
}

func (s *renewStore) written() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes
}

func (s *renewStore) stored() string {
	s.mockUserStore.mu.Lock()
	defer s.mockUserStore.mu.Unlock()
	return s.users["u1"].PasswordHash
}

type renewWorld struct {
	users          *renewStore
	handler        *AuthHandler
	name, password string
	former         string
}

func newRenewWorld(t *testing.T) *renewWorld {
	t.Helper()
	w := &renewWorld{users: &renewStore{mockUserStore: newMockUserStore()},
		name: testutil.FixtureToken("renew"), password: testutil.FixturePassword("renew")}
	salt := []byte("sixteen-byte-slt")
	// The former cost's shape at a size a test can afford many times.
	w.former = fmt.Sprintf("$argon2id$v=19$m=1024,t=3,p=4$%s$%s", base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(argon2.IDKey([]byte(w.password), salt, 3, 1024, 4, 32)))
	now := time.Now()
	w.users.users["u1"] = &domain.User{ID: "u1", Username: w.name, PasswordHash: w.former, Active: true, EmailVerifiedAt: &now, CreatedAt: &now}
	w.handler = NewAuthHandler(w.users, newMockTokenStore())
	return w
}

func (w *renewWorld) signIn(password string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, routeLogin, strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q}`, w.name, password)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	w.handler.Login(rec, req)
	return rec
}

func (w *renewWorld) mustSignIn(t *testing.T) {
	t.Helper()
	if rec := w.signIn(w.password); rec.Code != http.StatusOK {
		t.Fatalf("sign-in: %d %s", rec.Code, rec.Body.String())
	}
}

// aroundVerify runs after once the password was checked, before anything else.
func aroundVerify(t *testing.T, after func(hash string)) {
	previous := verifyPassword
	t.Cleanup(func() { verifyPassword = previous })
	verifyPassword = func(ctx context.Context, password, hash, client string) (bool, error) {
		ok, err := previous(ctx, password, hash, client)
		after(hash)
		return ok, err
	}
}

func TestSignInReplacesAnOldHashOnce(t *testing.T) {
	w := newRenewWorld(t)
	w.mustSignIn(t)
	renewed := w.users.stored()
	if renewed == w.former || auth.NeedsRehash(renewed) || !auth.CheckPassword(w.password, renewed) {
		t.Fatalf("stored after sign-in: %.40s", renewed)
	}
	w.mustSignIn(t)
	if w.users.written() != 1 || w.users.stored() != renewed {
		t.Fatalf("a current hash was written again: %d writes", w.users.written())
	}
}

func TestSignInRenewsNothingUnlessItSignsIn(t *testing.T) {
	cases := map[string]func(u *domain.User) (password string){
		"wrong password":  func(*domain.User) string { return "not-it" },
		"empty password":  func(*domain.User) string { return "" },
		"huge password":   func(*domain.User) string { return strings.Repeat("a", 1<<20) },
		"switched off":    func(u *domain.User) string { u.Active = false; return "" },
		"unproven e-mail": func(u *domain.User) string { u.EmailVerifiedAt = nil; return "" },
		"service account": func(u *domain.User) string { u.Kind = domain.UserKindService; return "" },
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			w := newRenewWorld(t)
			password := arrange(w.users.users["u1"])
			if password == "" && name != "empty password" {
				password = w.password
			}
			if rec := w.signIn(password); rec.Code == http.StatusOK {
				t.Fatalf("signed in: %s", rec.Body.String())
			}
			if w.users.written() != 0 || w.users.stored() != w.former {
				t.Fatal("the stored hash was touched")
			}
		})
	}
}

func TestSignInWorksWhenTheRenewedHashCannotBeWritten(t *testing.T) {
	for name, failure := range map[string]error{
		"read-only database": errors.New("cannot execute UPDATE in a read-only transaction"),
		"disk full":          errors.New("could not extend file: No space left on device"),
		"database gone":      errors.New("connection refused"),
	} {
		t.Run(name, func(t *testing.T) {
			w := newRenewWorld(t)
			w.users.fail = failure
			w.mustSignIn(t)
			if w.users.written() != 1 || w.users.stored() != w.former {
				t.Fatalf("writes=%d", w.users.written())
			}
		})
	}
}

func TestSignInDoesNotWaitForAHangingWriteOfTheRenewedHash(t *testing.T) {
	w := newRenewWorld(t)
	w.users.hang = true
	begin := time.Now()
	w.mustSignIn(t)
	if took := time.Since(begin); took > passwordRenewTimeout+2*time.Second || w.users.written() != 1 {
		t.Fatalf("took %v, writes %d", took, w.users.written())
	}
}

func TestSignInWorksWhenNoPlaceIsFreeToRenew(t *testing.T) {
	w := newRenewWorld(t)
	restore := func() {}
	t.Cleanup(func() { restore() })
	aroundVerify(t, func(string) { restore = auth.ConfigurePasswordGate(0, time.Millisecond) })
	w.mustSignIn(t)
	if w.users.written() != 0 || w.users.stored() != w.former {
		t.Fatal("a hash was written without a place in the gate")
	}
}

func TestAPasswordChangedDuringASignInWins(t *testing.T) {
	w := newRenewWorld(t)
	const changed = "$argon2id$v=19$m=19456,t=2,p=1$changed$changed"
	aroundVerify(t, func(string) {
		if err := w.users.UpdateUserPassword(context.Background(), w.name, changed); err != nil {
			t.Error(err)
		}
	})
	w.signIn(w.password)
	if w.users.stored() != changed {
		t.Fatalf("the sign-in put the old password back: %.40s", w.users.stored())
	}
}

func TestTwoSignInsAtOnceBothSucceedAndLeaveAWorkingHash(t *testing.T) {
	w := newRenewWorld(t)
	var arrived sync.WaitGroup
	arrived.Add(2)
	aroundVerify(t, func(string) { arrived.Done(); arrived.Wait() })
	restore := auth.ConfigurePasswordGate(8, 5*time.Second)
	t.Cleanup(restore)
	codes := make(chan int, 2)
	for range 2 {
		go func() { codes <- w.signIn(w.password).Code }()
	}
	if a, b := <-codes, <-codes; a != http.StatusOK || b != http.StatusOK {
		t.Fatalf("codes %d %d", a, b)
	}
	if stored := w.users.stored(); auth.NeedsRehash(stored) || !auth.CheckPassword(w.password, stored) {
		t.Fatalf("stored: %.40s", stored)
	}
}

// An unknown name is checked against a hash of today's cost, so it answers in
// the time of a wrong password for every account whose hash is current.
func TestAnUnknownNameCostsWhatACurrentHashCosts(t *testing.T) {
	w := newRenewWorld(t)
	var checked []string
	aroundVerify(t, func(hash string) { checked = append(checked, hash) })
	w.name = testutil.FixtureToken("nobody")
	if rec := w.signIn(w.password); rec.Code != http.StatusUnauthorized {
		t.Fatalf("code %d", rec.Code)
	}
	if len(checked) != 1 || auth.NeedsRehash(checked[0]) || w.users.written() != 0 {
		t.Fatalf("checked %d hashes, writes %d", len(checked), w.users.written())
	}
}
