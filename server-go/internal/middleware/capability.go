package middleware

import (
	"net/http"
	"path"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

// Capability tokens (EXC-365) are the credentials the platform's own services
// authenticate with. Unlike a human PAT they are default-deny: the table below
// is the complete list of requests a capability token may make, and everything
// else — every route not named here — is refused with 403 whatever the owning
// service principal's platform role would otherwise permit. The writes named
// here are the email relay, and the vault init/unseal and service-token
// management calls of the svc-bootstrap principal (EXC-485).
//
// Adding a route here widens what every existing service token can reach, so
// each entry names the narrowest capability that makes the call work.
const (
	vaultSecretPrefix = "/api/vault/secrets/"
	selfRoute         = "/api/auth/me"
	// emailRelayRoute is POST /internal/email/send — the server-to-server
	// mail relay the auth service calls; it has no mail SDK of its own.
	emailRelayRoute = "/internal/email/send"
	// The SSH bastion's calls (EXC-966).
	sshAuthorizeRoute = "/internal/ssh/authorize"
	sshRecheckRoute   = "/internal/ssh/recheck"
	sshReportRoute    = "/internal/ssh/report"
	sshEventsRoute    = "/internal/ssh/events"
	// revokedKeysRoute is the engine's read of the revoked API key list (EXC-1221).
	revokedKeysRoute = "/api/revoked-api-keys"
	// endedSessionsRoute is the auth service listing app sign-ins that are over (EXC-1325).
	endedSessionsRoute = "/api/ended-sessions"

	capResourceSessions = "sessions"
	capActionEnd        = "end"

	capResourceVault    = "vault"
	capResourcePolicies = "policies"
	capResourceProjects = "projects"
	capResourceEmail    = "email"
	capResourceTriage   = "triage"
	capResourceS3       = "s3gateway"
	// capResourceSSHBastion is the SSH bastion's three calls (EXC-966).
	capResourceSSHBastion = auth.ResourceSSHBastion
	capActionAuthorize    = "authorize"
	capActionRecheck      = "recheck"
	capActionReport       = "report"
	capActionServe        = "serve"
	capActionRead         = "read"
	capActionInfo         = "info"
	capActionSend         = "send"
	capActionWake         = "wake"
	capActionWrite        = "write"

	errBodyCapability = `{"error":"token is not permitted to call this endpoint"}`

	currentSegmentName = "."
	parentSegmentName  = ".."

	vaultInitRoute       = "/api/vault/init"
	vaultUnsealRoute     = "/api/vault/unseal"
	vaultStatusRoute     = "/api/vault/status"
	serviceAccountsRoute = "/api/admin/service-accounts"
	tokensRoute          = "/api/auth/tokens"
	triageQueueRoute     = "/api/admin/triage/queue"
	triageRunsRoute      = "/api/admin/triage/runs"
)

var (
	// projectInfoRoute is GET /api/projects/{projectId}/info — the engine's
	// per-project connection details and CORS origins.
	projectInfoRoute = regexp.MustCompile(`^/api/projects/[^/]+/info$`)
	// serviceAccountTokensRoute is GET /api/admin/service-accounts/{name}/tokens.
	serviceAccountTokensRoute = regexp.MustCompile(`^/api/admin/service-accounts/([^/]+)/tokens$`)
	// tokenByHashRoute and tokenRotateRoute name one token by its hash.
	tokenByHashRoute = regexp.MustCompile(`^/api/auth/tokens/[^/]+$`)
	tokenRotateRoute = regexp.MustCompile(`^/api/auth/tokens/[^/]+/rotate$`)
	tokenExpireRoute = regexp.MustCompile(`^/api/auth/tokens/[^/]+/expire$`)
	// permissionDocumentRoute is the engine's one read of a project's API
	// permissions (EXC-370); nothing below it is readable with a capability.
	permissionDocumentRoute = regexp.MustCompile(`^/api/provision/[^/]+/permissions$`)
	// projectWakeRoute is POST /api/provision/{projectId}/wake — the engine asking for a sleeping serverless
	// database to be woken when it cannot connect to it.
	projectWakeRoute = regexp.MustCompile(`^/api/provision/[^/]+/wake$`)
	// triageContextRoute and triageReportRoute are the abuse triage agent's per-review calls (EXC-756).
	// s3GatewayRoute is one of the S3 gateway's calls (EXC-630).
	// Every call the gateway makes is listed in wire.Names, so a call added there cannot be left without its capability.
	s3GatewayRoute     = regexp.MustCompile(`^` + regexp.QuoteMeta(wire.Path) + `(` + strings.Join(wire.Names, "|") + `)$`)
	triageContextRoute = regexp.MustCompile(`^/api/admin/triage/reviews/[0-9]+/context$`)
	triageReportRoute  = regexp.MustCompile(`^/api/admin/triage/reviews/[0-9]+/report$`)
)

// RequiredCapability returns the capability a request must be granted before a
// capability token may make it. ok=false means no capability can authorize the
// request — the gate refuses it outright.
func RequiredCapability(method, rawPath string) (auth.Capability, bool) {
	cleaned := normalizePath(rawPath)
	if want, ok := writeCapability(method, cleaned); ok {
		return want, true
	}
	if want, ok := triageCapability(method, cleaned); ok {
		return want, true
	}
	if method != http.MethodGet && method != http.MethodHead {
		return auth.Capability{}, false
	}
	if cleaned == vaultStatusRoute {
		return auth.VaultStatusCapability(), true
	}
	if cleaned == sshEventsRoute && method == http.MethodGet {
		return SSHBastionRecheckCapability(), true
	}
	if cleaned == sshKeysRoute {
		return SSHBastionKeysReadCapability(), true
	}
	if cleaned == sshDenyListRoute {
		return SSHBastionDenyListReadCapability(), true
	}
	if secret, ok := strings.CutPrefix(cleaned, vaultSecretPrefix); ok {
		if secret == "" {
			return auth.Capability{}, false
		}
		return auth.Capability{Resource: capResourceVault, Action: capActionRead, Selector: secret}, true
	}
	if cleaned == revokedKeysRoute || projectInfoRoute.MatchString(cleaned) {
		return ProjectInfoCapability(), true
	}
	if permissionDocumentRoute.MatchString(cleaned) {
		return auth.Capability{Resource: capResourcePolicies, Action: capActionRead}, true
	}
	if m := serviceAccountTokensRoute.FindStringSubmatch(cleaned); m != nil {
		return auth.ManageServiceTokensCapability(m[1]), true
	}
	return auth.Capability{}, false
}

// writeCapability names the few writes a capability token may make: relaying a transactional email, waking a sleeping serverless database, the S3
// gateway's and the SSH bastion's calls, and the vault lifecycle calls the bootstrap Job makes (EXC-485). They are checked before the
// read-only guard every other route is held to.
func writeCapability(method, cleaned string) (auth.Capability, bool) {
	if method != http.MethodPost {
		return auth.Capability{}, false
	}
	switch {
	case cleaned == endedSessionsRoute:
		return EndSessionsCapability(), true
	case cleaned == emailRelayRoute:
		return EmailRelayCapability(), true
	case projectWakeRoute.MatchString(cleaned):
		return ProjectWakeCapability(), true
	case s3GatewayRoute.MatchString(cleaned):
		return S3GatewayCapability(), true
	case cleaned == sshAuthorizeRoute:
		return SSHBastionAuthorizeCapability(), true
	case cleaned == sshRecheckRoute:
		return SSHBastionRecheckCapability(), true
	case cleaned == sshReportRoute:
		return SSHBastionReportCapability(), true
	case cleaned == vaultInitRoute:
		return auth.VaultInitCapability(), true
	case cleaned == vaultUnsealRoute:
		return auth.VaultUnsealCapability(), true
	}
	return auth.Capability{}, false
}

// triageCapability names the capability of the abuse triage agent's four routes (EXC-756).
func triageCapability(method, cleaned string) (auth.Capability, bool) {
	switch {
	case method == http.MethodPost && (triageReportRoute.MatchString(cleaned) || cleaned == triageRunsRoute):
		return TriageWriteCapability(), true
	case (method == http.MethodGet || method == http.MethodHead) && (cleaned == triageQueueRoute || triageContextRoute.MatchString(cleaned)):
		return TriageReadCapability(), true
	}
	return auth.Capability{}, false
}

// RequiresServiceTokenManager reports whether the request is one of the token
// management calls whose subject is named in the body or by a token hash:
// creating a service principal, minting a token, revoking or rotating one.
// The gate admits them for a token that manages any service principal's
// tokens; the handler then binds the subject to one the token names.
func RequiresServiceTokenManager(method, rawPath string) bool {
	cleaned := normalizePath(rawPath)
	switch method {
	case http.MethodPost:
		return cleaned == serviceAccountsRoute || cleaned == tokensRoute || tokenRotateRoute.MatchString(cleaned) || tokenExpireRoute.MatchString(cleaned)
	case http.MethodDelete:
		return tokenByHashRoute.MatchString(cleaned)
	}
	return false
}

// EmailRelayCapability is the capability POST /internal/email/send demands.
func EmailRelayCapability() auth.Capability {
	return auth.Capability{Resource: capResourceEmail, Action: capActionSend}
}

// EndSessionsCapability is what the auth service's token holds to end app
// sign-ins. The engine's token, which reads the list, does not hold it.
func EndSessionsCapability() auth.Capability {
	return auth.Capability{Resource: capResourceSessions, Action: capActionEnd}
}

// ProjectInfoCapability is the engine's read of the projects it serves. The
// revoked key list asks for the same one, which its token already holds.
func ProjectInfoCapability() auth.Capability {
	return auth.Capability{Resource: capResourceProjects, Action: capActionInfo, Selector: capActionRead}
}

// ProjectWakeCapability is what the engine's token holds to wake a sleeping serverless database. It wakes a
// database and reads nothing from it.
func ProjectWakeCapability() auth.Capability {
	return auth.Capability{Resource: capResourceProjects, Action: capActionWake}
}

// S3GatewayCapability is what the S3 gateway's token holds: its calls to the
// control plane, which answer for one access key at a time.
func S3GatewayCapability() auth.Capability {
	return auth.Capability{Resource: capResourceS3, Action: capActionServe}
}

// TriageReadCapability and TriageWriteCapability are what the abuse triage agent's
// token holds: read the review queue and context, post a report and a heartbeat.
// Neither can suspend, dismiss or change a review.
func TriageReadCapability() auth.Capability {
	return auth.Capability{Resource: capResourceTriage, Action: capActionRead}
}

func TriageWriteCapability() auth.Capability {
	return auth.Capability{Resource: capResourceTriage, Action: capActionWrite}
}

// normalizePath resolves "." and ".." the way the router will, so the gate can
// never be handed a path that decodes to a different route than it inspected.
// A trailing slash is dropped; path.Clean already does the rest.
func normalizePath(rawPath string) string {
	if rawPath == "" {
		return rawPath
	}
	return path.Clean(rawPath)
}

// hasDotSegment reports a "." or ".." path segment. The gate inspects the
// cleaned path but the router matches the path as sent, so a dot segment
// could be authorized as one route and served by another. No service
// legitimately sends one.
func hasDotSegment(rawPath string) bool {
	for _, segment := range strings.Split(rawPath, "/") {
		if segment == currentSegmentName || segment == parentSegmentName {
			return true
		}
	}
	return false
}

// CapabilityGate refuses any request a capability token is not permitted to
// make. Requests authenticated by an ordinary PAT, a session, or no token at
// all pass straight through — this layer adds no gate for them; the existing
// role, scope and project-access middleware remains their only authority.
//
// Mount it on the root router directly after auth.ExtractAuth so it sees every
// route, including ones added later that nobody remembered to consider.
func CapabilityGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := auth.GetToken(r.Context())
		if !auth.IsCapabilityToken(token) {
			next.ServeHTTP(w, r)
			return
		}
		// This gate reads the decoded r.URL.Path, but chi routes on the
		// escaped r.URL.RawPath and hands the vault handler the still-escaped
		// wildcard — so an escaped path would be authorized as one secret and
		// served as another. No path a service legitimately reads needs an
		// escape, so refuse the whole class instead of picking a form.
		if r.URL.RawPath != "" || hasDotSegment(r.URL.Path) {
			http.Error(w, errBodyCapability, http.StatusForbidden)
			return
		}
		if normalizePath(r.URL.Path) == selfRoute {
			next.ServeHTTP(w, r)
			return
		}
		if RequiresServiceTokenManager(r.Method, r.URL.Path) && auth.TokenManagesServiceTokens(token) {
			next.ServeHTTP(w, r)
			return
		}
		want, ok := RequiredCapability(r.Method, r.URL.Path)
		if !ok || !auth.TokenGrants(token, want) {
			http.Error(w, errBodyCapability, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireCapability is the converse of CapabilityGate: mount it on a route
// that exists only for a service principal and every other caller is refused.
// The gate above bounds what a capability token may reach but lets human PATs
// and sessions through untouched, so without this a logged-in studio user
// would reach a service-only route. Authentication itself stays with
// auth.RequireAuth, which answers 401 above this layer.
func RequireCapability(want auth.Capability) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			if !auth.TokenGrants(auth.GetToken(ctx), want) || !auth.MayExercise(auth.GetUser(ctx), want) {
				http.Error(w, errBodyCapability, http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// UnlessGrantedCapability wraps a guard so that a capability token whose list
// grants the capability this request needs passes without it. Mounted where a
// route family is otherwise reserved for unrestricted human credentials but
// one or two calls in it belong to a service (the vault lifecycle calls the
// bootstrap Job makes, EXC-485). Every other caller still meets the guard.
func UnlessGrantedCapability(guard func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		guarded := guard(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := auth.GetToken(r.Context())
			if auth.IsCapabilityToken(token) && !hasDotSegment(r.URL.Path) && r.URL.RawPath == "" {
				if want, ok := RequiredCapability(r.Method, r.URL.Path); ok && auth.TokenGrants(token, want) {
					next.ServeHTTP(w, r)
					return
				}
			}
			guarded.ServeHTTP(w, r)
		})
	}
}

// SSHBastionAuthorizeCapability is what POST /internal/ssh/authorize demands
// (EXC-966). Each of the bastion's calls has its own, so a token that may
// recheck or report cannot open a tunnel.
func SSHBastionAuthorizeCapability() auth.Capability {
	return auth.Capability{Resource: capResourceSSHBastion, Action: capActionAuthorize}
}

// SSHBastionRecheckCapability is what POST /internal/ssh/recheck demands.
func SSHBastionRecheckCapability() auth.Capability {
	return auth.Capability{Resource: capResourceSSHBastion, Action: capActionRecheck}
}

// SSHBastionReportCapability is what POST /internal/ssh/report demands.
func SSHBastionReportCapability() auth.Capability {
	return auth.Capability{Resource: capResourceSSHBastion, Action: capActionReport}
}
