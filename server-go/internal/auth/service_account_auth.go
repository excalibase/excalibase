package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ExtractAuthWithServiceAccounts is ExtractAuthRecorded that also accepts a service account key. With enabled
// false every request takes the ExtractAuthRecorded path alone and the service account table is never read.
//
// Only the Authorization header carries a service account key. When it does, that key is the one credential
// of the request: the session cookie is not consulted, and a key that fails is not rescued by one. A key in
// the cookie is no credential. A verified key puts a Principal in the context and no user, no token.
func ExtractAuthWithServiceAccounts(lookup TokenLookup, guard FailureGuard, recorder FailedKeyRecorder, accounts ServiceAccountKeyLookup, enabled func(context.Context) bool) func(http.Handler) http.Handler {
	users := ExtractAuthRecorded(lookup, guard, recorder)
	return func(next http.Handler) http.Handler {
		viaUsers := users(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, ok := serviceAccountBearer(r)
			if !ok || !enabled(r.Context()) {
				viaUsers.ServeHTTP(w, r)
				return
			}
			ctx, proceed := authenticateServiceAccount(w, r, accounts, guard, recorder, raw)
			if proceed {
				next.ServeHTTP(w, r.WithContext(ctx))
			}
		})
	}
}

const bearerPrefix = "Bearer "

func serviceAccountBearer(r *http.Request) (string, bool) {
	raw, found := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	return raw, found && IsServiceAccountKeyShaped(raw)
}

// authenticateServiceAccount judges the key the way an access key is judged: a key that does not verify
// leaves the request unauthenticated, is recorded like a refused access key, and spends the network's
// shared failure budget.
func authenticateServiceAccount(w http.ResponseWriter, r *http.Request, accounts ServiceAccountKeyLookup, guard FailureGuard, recorder FailedKeyRecorder, raw string) (context.Context, bool) {
	ctx := r.Context()
	addr := clientaddr.Network(clientaddr.FromRequest(r))
	identity, err := VerifyServiceAccountKeyRecorded(ctx, accounts, guard, recorder, addr, raw, time.Now())
	switch {
	case err == nil && identity.AccountID != "":
		return WithServiceAccountPrincipal(ctx, *identity), true
	case errors.Is(err, ErrServiceAccountKeyFailures):
		writeTooManyFailures(w)
		return ctx, false
	case storage.IsUnavailable(err):
		writeUnavailable(w)
		return ctx, false
	case errors.Is(err, ErrServiceAccountKeyExpired):
		return context.WithValue(ctx, authFailureKey, ErrCodeTokenExpired), true
	}
	return ctx, true
}
