package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/go-chi/chi/v5"
)

type deletionQueue struct {
	pending accountdelete.PendingKind
	err     error
}

func (q deletionQueue) AwaitingDeletion(context.Context, string) (accountdelete.PendingKind, error) {
	return q.pending, q.err
}

// A switched-off account is told why it is: waiting to be deleted is not a suspension.
func TestAuthLogin_SaysWhyTheAccountIsOff(t *testing.T) {
	cases := map[string]struct {
		queue DeletionQueue
		code  int
		say   string
	}{
		"suspended":           {deletionQueue{}, http.StatusForbidden, "this account is suspended"},
		"waiting for removal": {deletionQueue{pending: accountdelete.PendingCancellable}, http.StatusForbidden, "cancel link"},
		"no way back":         {deletionQueue{pending: accountdelete.PendingFinal}, http.StatusForbidden, "this account is being deleted"},
		"no deletion lookup":  {nil, http.StatusForbidden, "this account is suspended"},
		"lookup failed":       {deletionQueue{err: errors.New("db down")}, http.StatusInternalServerError, "sign-in failed"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			us := newMockUserStore()
			now := time.Now()
			username := testutil.FixtureToken("leaving")
			password := testutil.FixturePassword("leaving-login")
			us.users["u1"] = &domain.User{ID: "u1", Username: username, PasswordHash: testutil.FixtureVerifiableHash(password), EmailVerifiedAt: &now, CreatedAt: &now}
			h := NewAuthHandler(us, newMockTokenStore())
			h.SetDeletionQueue(tc.queue)

			r := chi.NewRouter()
			r.Post(routeLogin, h.Login)
			w := doRequest(r, "POST", routeLogin, fmt.Sprintf(`{"username":%q,"password":%q}`, username, password))

			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.say) {
				t.Fatalf("got %d %s, want %d %q", w.Code, w.Body.String(), tc.code, tc.say)
			}
		})
	}
}
