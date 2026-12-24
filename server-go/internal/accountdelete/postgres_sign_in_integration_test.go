//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A sign-in that read the account before its deletion was asked saves no
// session, so cancelling the deletion brings none back.
func TestPostgres_ASignInReadBeforeTheDeletionSavesNoSession(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	before, err := w.pg.FindUserByID(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	later := now.Add(time.Hour)
	err = w.pg.CreateSessionToken(auth.Stamp(ctx, before), &domain.AccessToken{
		TokenHash: "hash-read-before", TokenPrefix: "hash-rea", UserID: alice, Name: "login",
		Scopes: auth.ScopeSession, CreatedAt: &now, ExpiresAt: &later,
	}, domain.StudioSessionOrigin{Method: "login"})

	if !errors.Is(err, credgen.ErrStale) {
		t.Fatalf("saving the session: %v, want it refused", err)
	}
}
