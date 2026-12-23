//go:build integration

package main

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// The command runs beside the servers, on their database: a session it ends is refused by every copy.
func TestResetPasswordCommandEndsSessionsOnARunningServer(t *testing.T) {
	server, url := pgstore.NewWithURL(t)
	world := newPGWorldOn(t, server)
	admin := world.signUp("admin")
	world.setup(admin.session, http.MethodGet, "/api/auth/me", "", http.StatusOK)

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
}
