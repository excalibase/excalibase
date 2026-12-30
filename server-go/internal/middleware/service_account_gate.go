package middleware

import (
	"context"
	"encoding/json"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	errServiceAccountRefused = "a service account may not call this endpoint"
	errServiceAccountDenied  = "insufficient permissions"
	errServiceAccountUnknown = "project not found"
)

// accountDecideTimeout bounds the reads behind a service account's decision.
const accountDecideTimeout = 5 * time.Second

// AccountDecider answers whether a service account may make a request.
type AccountDecider interface {
	Decide(ctx context.Context, req decision.AccountRequest) decision.Decision
}

// ServiceAccountGate decides a service account's request before any handler runs. It answers 403 on every
// route whose row does not say ServiceAccount, on every request no row matches and on a path the router and
// the matcher could read differently; for a route that does say yes it asks the decider, and only an allow
// reaches the handler, carrying the permit that says what was allowed. A public route answers a service account
// as it answers anyone, with the account taken out of the context. Every other caller passes untouched. A nil
// decider refuses every account.
//
// Mount it on the root router right after the authentication middleware, so it covers routes added later.
func ServiceAccountGate(decider AccountDecider) func(http.Handler) http.Handler {
	return serviceAccountGateOver(routepolicy.LookupMatch, decider)
}

// rowLookup finds the route a request reaches.
type rowLookup func(method, path string) (routepolicy.Match, bool)

func serviceAccountGateOver(lookup rowLookup, decider AccountDecider) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return serviceAccountGate(lookup, decider, next) }
}

func serviceAccountGate(lookup rowLookup, decider AccountDecider, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, isAccount := auth.GetServiceAccountPrincipal(r.Context())
		if !isAccount {
			next.ServeHTTP(w, r)
			return
		}
		match, found := lookup(r.Method, routedPath(r))
		switch {
		case found && match.Row.Auth == routepolicy.AuthPublic:
			next.ServeHTTP(w, r.WithContext(auth.WithoutServiceAccountPrincipal(r.Context())))
		case !found || !match.Row.ServiceAccount || !cleanPath(r, match.Row):
			writeServiceAccountRefused(w)
		default:
			serveDecided(w, r, next, decider, match, account)
		}
	})
}

// cleanPath is whether the matcher and the router read the path as the same route.
func cleanPath(r *http.Request, row routepolicy.Row) bool {
	return decision.CheckPath(r.URL.Path, r.URL.RawPath, &row) == decision.PathClean
}

func serveDecided(w http.ResponseWriter, r *http.Request, next http.Handler, decider AccountDecider, match routepolicy.Match, account auth.Principal) {
	if decider == nil {
		writeAccountUnavailable(w)
		return
	}
	request := decision.AccountRequest{Match: match, Method: r.Method, AccountID: account.ID, OrgID: account.OrgID}
	answer, err := storage.Within(r.Context(), accountDecideTimeout, func(ctx context.Context) (decision.Decision, error) {
		return decider.Decide(ctx, request), nil
	})
	if err != nil {
		writeAccountUnavailable(w)
		return
	}
	if !answer.Allowed {
		writeAccountDenial(w, answer)
		return
	}
	permit := auth.ServiceAccountPermit{
		AccountID: account.ID, OrgID: account.OrgID, ProjectID: answer.Target.ProjectID, TargetID: answer.Target.PathID, Action: string(answer.Action),
	}
	next.ServeHTTP(w, r.WithContext(auth.WithServiceAccountPermit(r.Context(), permit)))
}

// routedPath is the path chi routes on: the escaped form when the request has one, so a path that decodes to a
// public route cannot be served as another.
func routedPath(r *http.Request) string {
	if r.URL.RawPath != "" {
		return r.URL.RawPath
	}
	return r.URL.Path
}

// writeAccountDenial says no in the words a person's refusal uses, and no more: a resource that is not the
// account's is told as one that does not exist, and the reason stays out of the body.
func writeAccountDenial(w http.ResponseWriter, answer decision.Decision) {
	switch answer.Status {
	case http.StatusNotFound:
		writeAccountError(w, http.StatusNotFound, errServiceAccountUnknown)
	case http.StatusForbidden:
		writeAccountError(w, http.StatusForbidden, errServiceAccountDenied)
	default:
		writeAccountUnavailable(w)
	}
}

func writeAccountUnavailable(w http.ResponseWriter) {
	overbreak.NothingRan(w)
	w.Header().Set(headerRetryAfter, "5")
	writeAccountError(w, http.StatusServiceUnavailable, "service temporarily unavailable")
}

func writeServiceAccountRefused(w http.ResponseWriter) {
	writeAccountError(w, http.StatusForbidden, errServiceAccountRefused)
}

func writeAccountError(w http.ResponseWriter, status int, message string) {
	w.Header().Set(headerContentType, jsonContentType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{jsonErrorKey: message})
}
