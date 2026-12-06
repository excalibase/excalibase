package main

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/go-chi/chi/v5"
)

// sshWiringStore is a platform store that is never read: a wrong password is
// refused before any key or challenge is looked at.
type sshWiringStore struct{ storage.PlatformStore }

func (sshWiringStore) DB() *sql.DB { return nil }

func (sshWiringStore) StudioPasswordless(context.Context, string) (bool, error) { return false, nil }

func (sshWiringStore) LogAudit(context.Context, *domain.AuditEntry) error { return nil }

type noTwoStep struct{ storage.StudioMFAStore }

func (noTwoStep) StudioMFA(context.Context, string) (*domain.StudioMFA, error) { return nil, nil }

// The handler main builds asks for the password again: a wrong one is a 403.
// A 503 here means the fresh sign-in was not wired and nobody can add a key.
func TestNewSSHKeysHandler_IsWiredToAskForThePasswordAgain(t *testing.T) {
	authHandler := handler.NewAuthHandler(struct{ storage.UserStore }{}, struct{ storage.TokenStore }{})
	fresh := handler.NewStudioMFAHandler(noTwoStep{}, nil, authHandler)
	sshHandler := newSSHKeysHandler(config.AppConfig{}, sshWiringStore{}, fresh, email.NewNoopSender(), ratelimit.NewMemory())

	user := &domain.User{ID: "wiring-user", Email: "dev@example.test", Active: true,
		PasswordHash: testutil.FixtureVerifiableHash(testutil.FixturePassword("ssh-wiring"))}
	router := chi.NewRouter()
	router.Route("/api/auth/ssh-keys", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				next.ServeHTTP(w, req.WithContext(auth.SetUser(req.Context(), user)))
			})
		})
		sshHandler.Routes(r)
	})
	req := httptest.NewRequest(http.MethodPost, sshKeysRoute, strings.NewReader(`{"name":"laptop","password":"not-the-password"}`))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "incorrect password") {
		t.Fatalf("a wrong password = %d %s, want 403", rec.Code, rec.Body)
	}
}

type markedPasswordless struct {
	sshWiringStore
	marked string
}

func (m markedPasswordless) StudioPasswordless(_ context.Context, userID string) (bool, error) {
	return userID == m.marked, nil
}

// The handler main builds reads the no-password mark from the platform store:
// a marked account is told its adds are confirmed by email, any other by password.
func TestNewSSHKeysHandler_ReadsTheNoPasswordMarkFromTheStore(t *testing.T) {
	authHandler := handler.NewAuthHandler(struct{ storage.UserStore }{}, struct{ storage.TokenStore }{})
	fresh := handler.NewStudioMFAHandler(noTwoStep{}, nil, authHandler)
	newSSHKeysHandler(config.AppConfig{}, markedPasswordless{marked: "provider-only"}, fresh, email.NewNoopSender(), ratelimit.NewMemory())
	for userID, want := range map[string]bool{"provider-only": true, "has-a-password": false} {
		got, err := fresh.ConfirmsByEmail(context.Background(), userID)
		if err != nil || got != want {
			t.Errorf("%s: confirms by email = %v, %v", userID, got, err)
		}
	}
}

// Each account gets ten confirm attempts a minute, whatever address they come from.
func TestNewSSHKeysHandler_LimitsConfirmAttemptsPerAccount(t *testing.T) {
	authHandler := handler.NewAuthHandler(struct{ storage.UserStore }{}, struct{ storage.TokenStore }{})
	fresh := handler.NewStudioMFAHandler(noTwoStep{}, nil, authHandler)
	sshHandler := newSSHKeysHandler(config.AppConfig{}, sshWiringStore{}, fresh, email.NewNoopSender(), ratelimit.NewMemory())
	current := &domain.User{ID: "busy", Active: true}
	router := chi.NewRouter()
	router.Route("/api/auth/ssh-keys", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				next.ServeHTTP(w, req.WithContext(auth.SetUser(req.Context(), current)))
			})
		})
		sshHandler.Routes(r)
	})
	confirm := func() int {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, sshKeysRoute+"confirm", strings.NewReader(`not json`)))
		return rec.Code
	}
	for n := 0; n < sshKeyConfirmsPerMinute; n++ {
		if code := confirm(); code != http.StatusBadRequest {
			t.Fatalf("attempt %d = %d", n, code)
		}
	}
	if code := confirm(); code != http.StatusTooManyRequests {
		t.Fatalf("attempt past the limit = %d", code)
	}
	current = &domain.User{ID: "quiet", Active: true}
	if code := confirm(); code != http.StatusBadRequest {
		t.Fatalf("another account was limited too: %d", code)
	}
	if sshKeyConfirmsPerMinute != 10 {
		t.Fatalf("limit = %d", sshKeyConfirmsPerMinute)
	}
}
