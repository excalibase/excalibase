package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type contextKey string

const (
	userKey           contextKey = "auth_user"
	tokenKey          contextKey = "auth_token"
	authFailureKey    contextKey = "auth_failure"
	contentTypeJSON              = "application/json"
	headerContentType            = "Content-Type"
)

// TokenLookup abstracts token + user lookup for the middleware.
type TokenLookup interface {
	FindByTokenHash(ctx context.Context, hash string) (*domain.AccessToken, error)
	FindUserByID(ctx context.Context, id string) (*domain.User, error)
}

// SetUser returns a new context with the given user set (for testing).
func SetUser(ctx context.Context, u *domain.User) context.Context {
	return context.WithValue(ctx, userKey, u)
}

// GetUser returns the authenticated user from context, or nil.
func GetUser(ctx context.Context) *domain.User {
	u, _ := ctx.Value(userKey).(*domain.User)
	return u
}

// SessionCookieName is the cookie that holds the studio's session PAT.
// Operators invoking the API from CI/scripts use the Authorization header
// instead — both paths land on ExtractAuth.
const SessionCookieName = HostCookiePrefix + LegacySessionCookieName

// extractRawToken returns the raw bearer token from either the
// Authorization header (CI/scripts) or the session cookie (studio). Header
// wins when both are present so explicit overrides work.
func extractRawToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	if value, ok := ReadCookie(r, LegacySessionCookieName); ok {
		return value
	}
	return ""
}

// ExtractAuth reads the bearer token (header or cookie), hashes it, and
// looks up the user. Expired tokens are rejected — the request continues
// unauthenticated (so public routes such as login still work with a stale
// cookie) and RequireAuth then 401s with the token_expired code.
func ExtractAuth(lookup TokenLookup) func(http.Handler) http.Handler {
	return ExtractAuthGuarded(lookup, nil)
}

// authenticateRaw resolves a presented credential: an access key by its ID, any
// other string as a legacy token by hash. failed is true when an access key was
// presented and did not verify, for the failure budget.
func authenticateRaw(ctx context.Context, lookup TokenLookup, raw string) (out context.Context, failed bool, err error) {
	if !IsAccessKeyShaped(raw) {
		out, err = authenticate(ctx, lookup, HashToken(raw))
		return out, false, err
	}
	lookupCtx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	token, err := resolveAccessKey(lookupCtx, lookup, raw)
	if err != nil {
		return ctx, false, err
	}
	if token == nil {
		return ctx, true, nil
	}
	out, err = authorizeToken(ctx, lookupCtx, lookup, token)
	return out, false, err
}

// authenticate resolves a token hash to a user and returns the enriched
// context. An expired token leaves a failure marker instead of a user.
// A lookup the database could not answer returns an error satisfying
// storage.IsUnavailable; any other failure reads as "not authenticated".
func authenticate(ctx context.Context, lookup TokenLookup, hash string) (context.Context, error) {
	lookupCtx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	token, err := lookup.FindByTokenHash(lookupCtx, hash)
	if storage.IsUnavailable(err) {
		return ctx, err
	}
	if token == nil {
		return ctx, nil
	}
	return authorizeToken(ctx, lookupCtx, lookup, token)
}

// authorizeToken finishes authentication for a token whose secret is already
// proven: expiry, the owning user, last_used.
func authorizeToken(ctx, lookupCtx context.Context, lookup TokenLookup, token *domain.AccessToken) (context.Context, error) {
	now := time.Now()
	if TokenExpiredAt(token, now) {
		return context.WithValue(ctx, authFailureKey, ErrCodeTokenExpired), nil
	}
	user, err := lookup.FindUserByID(lookupCtx, token.UserID)
	if storage.IsUnavailable(err) {
		return ctx, err
	}
	if user == nil || !user.Active {
		return ctx, nil
	}
	recordLastUsed(ctx, lookup, token, now)
	ctx = context.WithValue(ctx, userKey, user)
	return context.WithValue(ctx, tokenKey, token), nil
}

// lookupTimeout bounds the two lookups every authenticated request makes, so
// a stuck pool costs a caller seconds, not the minutes a 401 used to take.
const lookupTimeout = 5 * time.Second

// writeUnavailable answers 503: the token was not judged.
func writeUnavailable(w http.ResponseWriter) {
	w.Header().Set(headerContentType, contentTypeJSON)
	w.Header().Set("Retry-After", "5")
	w.WriteHeader(http.StatusServiceUnavailable)
	json.NewEncoder(w).Encode(map[string]string{"error": "service temporarily unavailable", "code": ErrCodeUnavailable})
}

// recordLastUsed persists last_used at most once per throttle window per
// token. Best-effort: a failed write must never fail the request.
func recordLastUsed(ctx context.Context, lookup TokenLookup, token *domain.AccessToken, now time.Time) {
	recorder, ok := lookup.(LastUsedRecorder)
	if !ok || !lastUsedStale(token, now) {
		return
	}
	// A bookkeeping write must not hold a request on a full pool.
	touchCtx, cancel := context.WithTimeout(ctx, lastUsedTimeout)
	defer cancel()
	_ = recorder.TouchTokenLastUsed(touchCtx, token.TokenHash, now)
}

const lastUsedTimeout = time.Second

// authFailure returns the machine-readable reason ExtractAuth refused the
// presented token, or "" when no token was presented or it was unknown.
func authFailure(ctx context.Context) string {
	code, _ := ctx.Value(authFailureKey).(string)
	return code
}

// SetToken returns a new context with the given token set (for testing).
func SetToken(ctx context.Context, t *domain.AccessToken) context.Context {
	return context.WithValue(ctx, tokenKey, t)
}

// GetToken returns the AccessToken used to authenticate the current
// request, or nil. Useful for handlers that need to check scope.
func GetToken(ctx context.Context) *domain.AccessToken {
	t, _ := ctx.Value(tokenKey).(*domain.AccessToken)
	return t
}

// RequireScope rejects the request if the authenticating token does not
// carry the named scope. Tokens with no scopes set are treated as legacy
// "all-purpose" tokens and pass through (backwards compat — pre-existing
// PATs predate the scopes column). New tokens always carry at least one
// scope, so this branch only fires for legacy data.
func RequireScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t := GetToken(r.Context())
			if t == nil || !TokenHasScope(t, scope) {
				writeForbidden(w, "token lacks required scope: "+scope)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// TokenHasScope reports whether t carries the given scope. Empty Scopes =
// legacy "all-purpose" — passes any scope check.
func TokenHasScope(t *domain.AccessToken, scope string) bool {
	if t == nil {
		return false
	}
	if t.Scopes == "" {
		return true
	}
	for _, s := range strings.Split(t.Scopes, ",") {
		if strings.TrimSpace(s) == scope {
			return true
		}
	}
	return false
}

// RequireAuth rejects requests without a valid authenticated user, and
// enforces the authenticating token's scopes against the request method.
//
// The scope check lives here, not at each call site, because it is an
// absence that no diff review surfaces: RequireProjectAccess used to be the
// only place that ran it, so every route without a {projectId} — platform
// users, service accounts, tier configs, parameter groups —
// let a read-only PAT write (EXC-396). Every authenticated subtree mounts
// RequireAuth, so mounting the check here covers routes added later too.
//
// Sessions, legacy all-purpose tokens and write-capable PATs are unaffected;
// capability tokens stay governed by middleware.CapabilityGate on top.
func RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if GetUser(r.Context()) == nil {
			writeUnauthorized(w, authFailure(r.Context()))
			return
		}
		if !TokenAllowsMethod(GetToken(r.Context()), r.Method) {
			writeForbidden(w, "token lacks required scope: "+ScopeWrite)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireUnrestrictedCredential refuses a narrowed PAT on the routes that
// hand out or destroy platform-wide authority. See IsUnrestrictedCredential
// for why a scope-restricted or project-bound token is not enough there.
func RequireUnrestrictedCredential(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !IsUnrestrictedCredential(GetToken(r.Context())) {
			writeForbidden(w, "this route requires a session or an unrestricted token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireUnrestrictedCredentialForWrites is the method-aware variant: reads
// pass untouched, so the service principals that fetch one named secret keep
// working, but anything that creates, overwrites or destroys the material
// behind the route refuses a narrowed PAT. Mounted on the vault subtree, where
// a project-bound credential must never reach platform-wide key material.
func RequireUnrestrictedCredentialForWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		RequireUnrestrictedCredential(next).ServeHTTP(w, r)
	})
}

// RequireSessionOrUnboundCredential lets a session through, and a PAT that is
// bound to no project. It guards cross-tenant reads that a triage reader may
// make with a read-only token; a project-bound token must never see every tenant.
func RequireSessionOrUnboundCredential(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := GetToken(r.Context())
		if !IsSessionToken(token) && (token == nil || token.ProjectID != "") {
			writeForbidden(w, "this route needs a Studio sign-in or a token that is not bound to one project")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireUnboundCredential refuses a project-bound PAT. It guards the routes
// that make a new project: a credential narrowed to one project must not
// create another, but an unbound token with write scope may (Studio mints
// those for automation), and a read-only one is already refused by the
// write gate.
func RequireUnboundCredential(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token := GetToken(r.Context()); token != nil && token.ProjectID != "" {
			writeForbidden(w, "a token bound to one project cannot create projects")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireWriteCapableForSecrets refuses a write-less PAT on a route that
// returns credential or secret material (routepolicy Discloses: Secret).
func RequireWriteCapableForSecrets(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !TokenMayRevealSecrets(GetToken(r.Context())) {
			writeForbidden(w, "this route requires a write-capable credential")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// writeForbidden emits the 403 body used by the token-level gates.
func writeForbidden(w http.ResponseWriter, message string) {
	w.Header().Set(headerContentType, contentTypeJSON)
	w.WriteHeader(http.StatusForbidden)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// writeUnauthorized emits the 401 body. An expired token carries a distinct
// code so clients can prompt for rotation instead of a generic re-login.
func writeUnauthorized(w http.ResponseWriter, code string) {
	body := map[string]string{"error": "authentication required"}
	if code == ErrCodeTokenExpired {
		body["error"] = "token expired"
		body["code"] = code
	}
	w.Header().Set(headerContentType, contentTypeJSON)
	w.WriteHeader(http.StatusUnauthorized)
	json.NewEncoder(w).Encode(body)
}

// RequirePermission checks if the authenticated user has the given permission.
func RequirePermission(perm Permission) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := GetUser(r.Context())
			if user == nil || !HasPermission(user.Role, perm) {
				writeForbidden(w, "insufficient permissions")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireSessionCredential accepts only the session Studio signs in with. A
// personal access token or service token never passes a second step, so it
// must not be able to change what the second step protects (EXC-14).
func RequireSessionCredential(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := GetToken(r.Context())
		if token == nil || !scopeSet(token.Scopes)[ScopeSession] {
			writeForbidden(w, "this route requires a signed-in session")
			return
		}
		next.ServeHTTP(w, r)
	})
}
