//go:build integration

package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A change that ends the account's sessions also refuses the one a sign-in that
// read the account before it has yet to save.
func TestSessions_ASignInReadBeforeTheChangeSavesNone(t *testing.T) {
	for name, change := range map[string]func(*testing.T, mailedReset, *domain.User){
		"the second step is turned on": func(t *testing.T, m mailedReset, before *domain.User) {
			ctx := auth.Stamp(context.Background(), before)
			if err := m.store.BeginStudioMFA(ctx, before.ID); err != nil {
				t.Fatal(err)
			}
			if err := m.store.ConfirmStudioMFA(ctx, before.ID, 1, []string{"recovery-hash"}, time.Now()); err != nil {
				t.Fatal(err)
			}
		},
		"an unproven password is discarded": func(t *testing.T, m mailedReset, before *domain.User) {
			if err := m.store.DiscardUserPassword(context.Background(), before.ID, "!unusable"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMailedReset(t)
			before := m.account(t)
			change(t, m, before)

			now := time.Now()
			later := now.Add(time.Hour)
			err := m.store.CreateSessionToken(auth.Stamp(context.Background(), before), &domain.AccessToken{
				TokenHash: "hash-read-before", TokenPrefix: "hash-rea", UserID: before.ID, Name: "login",
				Scopes: auth.ScopeSession, CreatedAt: &now, ExpiresAt: &later,
			}, domain.StudioSessionOrigin{Method: "login"})
			if !errors.Is(err, credgen.ErrStale) {
				t.Fatalf("saving the session: %v, want it refused", err)
			}
		})
	}
}
