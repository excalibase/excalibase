//go:build integration

package main

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// The command runs beside the servers, on their database: a session it ends is refused by every copy.
func TestResetPasswordCommandEndsSessionsOnARunningServer(t *testing.T) {
	server, url := pgstore.NewWithURL(t)
	world := newPGWorldOn(t, server)
	admin := world.signUp("admin")
	world.setup(admin.session, http.MethodGet, "/api/auth/me", "", http.StatusOK)
	key := world.token(admin, map[string]any{})
	world.setup(key, http.MethodGet, "/api/auth/me", "", http.StatusOK)
	if err := server.CreateStudioMFAChallenge(credgen.With(context.Background(), admin.id, mustUser(t, server, admin.id).CredentialGeneration), "half-done", admin.id, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	command, err := postgres.New(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Close() })
	if err := runPasswordReset(context.Background(), command, admin.name, io.Discard); err != nil {
		t.Fatal(err)
	}

	if code, body := world.call(admin.session, http.MethodGet, "/api/auth/me", ""); code != http.StatusUnauthorized {
		t.Fatalf("the old session answers %d %s, want 401", code, body)
	}
	if code, body := world.call(key, http.MethodGet, "/api/auth/me", ""); code != http.StatusUnauthorized {
		t.Fatalf("the old access key answers %d %s, want 401", code, body)
	}
	if user, err := server.StudioMFAChallengeUser(context.Background(), "half-done", time.Now()); err == nil && user != "" {
		t.Fatalf("the half done two-step sign-in of %s is still open", user)
	}
}

func mustUser(t *testing.T, store *postgres.Store, id string) *domain.User {
	t.Helper()
	user, err := store.FindUserByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return user
}
