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
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

// sshWiringStore is a platform store that is never read: a wrong password is
// refused before any key or challenge is looked at.
type sshWiringStore struct{ storage.PlatformStore }

func (sshWiringStore) DB() *sql.DB { return nil }

func (sshWiringStore) LogAudit(context.Context, *domain.AuditEntry) error { return nil }

type noTwoStep struct{ storage.StudioMFAStore }

func (noTwoStep) StudioMFA(context.Context, string) (*domain.StudioMFA, error) { return nil, nil }

// The handler main builds asks for the password again: a wrong one is a 403.
// A 503 here means the fresh sign-in was not wired and nobody can add a key.
func TestNewSSHKeysHandler_IsWiredToAskForThePasswordAgain(t *testing.T) {
	tokens := fakestore.NewTokens()
	authHandler := handler.NewAuthHandler(tokens, tokens)
	fresh := handler.NewStudioMFAHandler(noTwoStep{}, nil, authHandler)
	sshHandler := newSSHKeysHandler(config.AppConfig{}, sshWiringStore{}, fresh, email.NewNoopSender())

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
