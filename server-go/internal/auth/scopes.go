package auth

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Token scopes. A token carries a comma-separated set; empty means a legacy
// all-purpose token created before the scopes column existed.
const (
	// ScopeSession is stamped on the token minted by /login; it is never
	// accepted from a token-creation request.
	ScopeSession = "session"
	// ScopeRead allows safe methods (GET/HEAD) only.
	ScopeRead = "read"
	// ScopeWrite allows mutating methods on project-scoped routes.
	ScopeWrite = "write"
	// ScopeAdmin is a superset of write kept for pre-existing tokens.
	ScopeAdmin = "admin"
	// ScopeMetricsRead is a metrics key (EXC-657): it reads one project's
	// Prometheus endpoint and is refused everywhere else. Only that project's
	// metrics-keys route mints it, so it is not creatable here.
	ScopeMetricsRead = "metrics:read"
)

// creatableScopes are the scopes a caller may request on a new PAT.
var creatableScopes = map[string]bool{ScopeRead: true, ScopeWrite: true, ScopeAdmin: true}

// writeScopes are the scopes that permit a mutating request.
var writeScopes = []string{ScopeSession, ScopeWrite, ScopeAdmin}

// NormalizeScopes validates a requested scope list and returns it as the
// canonical comma-separated form (trimmed, deduplicated, sorted). An empty
// list yields "" — a legacy all-purpose token.
func NormalizeScopes(requested []string) (string, error) {
	seen := map[string]bool{}
	for _, raw := range requested {
		scope := strings.TrimSpace(raw)
		if !creatableScopes[scope] {
			return "", fmt.Errorf("unknown scope: %q", scope)
		}
		seen[scope] = true
	}
	out := make([]string, 0, len(seen))
	for scope := range seen {
		out = append(out, scope)
	}
	sort.Strings(out)
	return strings.Join(out, ","), nil
}

// IsMetricsKey reports whether t is a metrics key. It checks the scope set
// itself: TokenHasScope would count a legacy empty-scope token as one.
func IsMetricsKey(t *domain.AccessToken) bool {
	return t != nil && scopeSet(t.Scopes)[ScopeMetricsRead]
}

// TokenBoundToProject reports whether the token may act on projectID. A nil
// or unbound token is not restricted; a bound token only reaches its own
// project.
func TokenBoundToProject(t *domain.AccessToken, projectID string) bool {
	if t == nil || t.ProjectID == "" {
		return true
	}
	return t.ProjectID == projectID
}

// TokenAllowsMethod reports whether the token's scopes permit the HTTP
// method. Safe methods are always allowed; mutating ones need a write-capable
// scope. A nil token or legacy empty scopes pass (see RequireScope).
func TokenAllowsMethod(t *domain.AccessToken, method string) bool {
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
		return true
	}
	return tokenCanWrite(t)
}

// TokenMayRevealSecrets reports whether the token may be handed credential or
// secret material. A password read with a read-only token would let it write
// by another door, so a write-less PAT is refused whatever the method. A
// capability token stays governed by the capability gate (EXC-365).
func TokenMayRevealSecrets(t *domain.AccessToken) bool {
	return IsCapabilityToken(t) || tokenCanWrite(t)
}

// tokenCanWrite reports whether the token's scopes permit a mutating request.
// A nil token or legacy empty scopes pass (see RequireScope).
func tokenCanWrite(t *domain.AccessToken) bool {
	if t == nil || t.Scopes == "" {
		return true
	}
	for _, scope := range writeScopes {
		if TokenHasScope(t, scope) {
			return true
		}
	}
	return false
}

// IsSessionToken reports whether a request was authenticated by a browser
// session rather than a personal access token. /login and /register are the
// only places that stamp ScopeSession, and NormalizeScopes refuses it from a
// creation request, so the scope is the one reliable discriminator.
func IsSessionToken(t *domain.AccessToken) bool {
	if t == nil || t.Scopes == "" {
		return false
	}
	return scopeSet(t.Scopes)[ScopeSession]
}

// IsUnrestrictedCredential reports whether the credential authenticating a
// request carries no restriction of its own: a browser session, or a legacy
// all-purpose PAT with neither scopes, a project binding nor a key policy. A capability
// token is never unrestricted however wide its permission list looks — its
// authority is delegated to a machine, not held by the user directly.
//
// It is the gate on the doors that hand out platform-wide authority (minting
// or rotating a capability token, creating or deleting a service principal):
// those grants outlive any narrowing on the credential that asked for them,
// so a restricted PAT must not be a door to one.
func IsUnrestrictedCredential(t *domain.AccessToken) bool {
	if t == nil || IsCapabilityToken(t) {
		return false
	}
	if IsSessionToken(t) {
		return true
	}
	return t.Scopes == "" && t.ProjectID == "" && t.PolicyRef == ""
}

// ScopesSubsetOf reports whether every scope in requested is one the holder
// already carries. An empty holder set is the legacy all-purpose token, which
// restricts nothing; an empty requested set asks for an all-purpose token,
// which only an all-purpose holder may grant.
func ScopesSubsetOf(requested, holder string) bool {
	if holder == "" {
		return true
	}
	if requested == "" {
		return false
	}
	granted := scopeSet(holder)
	for scope := range scopeSet(requested) {
		if !granted[scope] {
			return false
		}
	}
	return true
}

// ProjectBindingWithin reports whether a new token's project binding stays
// inside the holder's. An unbound holder may bind anywhere it can reach; a
// bound holder may only mint tokens for its own project, never an unbound one.
func ProjectBindingWithin(requested, holder string) bool {
	if holder == "" {
		return true
	}
	return requested == holder
}

func scopeSet(scopes string) map[string]bool {
	set := map[string]bool{}
	for _, scope := range strings.Split(scopes, ",") {
		if trimmed := strings.TrimSpace(scope); trimmed != "" {
			set[trimmed] = true
		}
	}
	return set
}
