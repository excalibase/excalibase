package routepolicy

import (
	"github.com/excalibase/provisioning-poc/internal/authz"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	parameterGroupRoute = "/api/parameter-groups/{name}"
	vaultSecretsRoute   = "/api/vault/secrets/*"
)

// get, post and so on keep the table itself readable — the rows are data, and
// a row should fit on one line's worth of thought.
var (
	get     = []string{http.MethodGet}
	post    = []string{http.MethodPost}
	put     = []string{http.MethodPut}
	patch   = []string{http.MethodPatch}
	del     = []string{http.MethodDelete}
	getHead = []string{http.MethodGet, http.MethodHead}
	getPost = []string{http.MethodGet, http.MethodPost}
	options = []string{http.MethodOptions}
	anyVerb = []string{MethodAll}
)

const (
	permManageUsers = string(auth.PermManageUsers)
	permManageSetup = string(auth.PermManageSetup)
	permManageOrgs  = string(auth.PermManageOrgs)
	permViewAny     = string(auth.PermViewAny)
	permDelete      = string(auth.PermDelete)
	permCredentials = string(auth.PermViewCredentials)

	roleViewer    = domain.OrgRoleViewer
	roleDeveloper = domain.OrgRoleDeveloper
	roleAdmin     = domain.OrgRoleAdmin
	roleOwner     = domain.OrgRoleOwner
)

// publicRows take no credential. Each one is public on purpose; the note says
// why, because "no auth" is the single most expensive thing to get wrong.
var publicRows = []Row{
	{Methods: get, Pattern: "/healthz", Auth: AuthPublic, Discloses: NoSecret, Note: "liveness probe"},
	{Methods: get, Pattern: "/readyz", Auth: AuthPublic, Discloses: NoSecret, Note: "readiness probe; says draining, database or sealed vault in a word, never the error"},
	{Methods: get, Pattern: "/api/config", Auth: AuthPublic, Discloses: NoSecret, Note: "deployment mode and whether app hosting is mounted; the studio reads it before login"},
	{Methods: getHead, Pattern: "/metrics", Trust: trustNone, Auth: AuthPublic, Discloses: NoSecret, Note: "Prometheus scrape target; served on the internal listener only, the edge gets 404"},

	{Methods: post, Pattern: "/api/auth/register", Trust: trustNone, Auth: AuthPublic, Note: "rate-limited per IP; invite-only mode gates it in the handler"},
	{Methods: post, Pattern: "/api/auth/login", Trust: trustNone, Auth: AuthPublic},
	{Methods: post, Pattern: "/api/auth/login/mfa", Trust: trustNone, Auth: AuthPublic, Note: "second sign-in step (EXC-14): the single-use interim token from the password or provider step plus a code; rate-limited per IP, per interim token and per account"},
	{Methods: get, Pattern: "/api/auth/oauth/providers", Auth: AuthPublic, Discloses: NoSecret, Note: "Studio shows a sign-in button per configured provider"},
	{Methods: get, Pattern: "/api/auth/oauth/{provider}/start", Auth: AuthPublic, Discloses: NoSecret, Note: "someone signing in has no session yet; rate-limited per IP"},
	{Methods: get, Pattern: "/api/auth/oauth/{provider}/callback", Auth: AuthPublic, Discloses: NoSecret, Note: "the browser-bound state and the PKCE-verified code are the credential; rate-limited per IP"},
	{Methods: get, Pattern: "/api/auth/setup-status", Auth: AuthPublic, Discloses: NoSecret, Note: "first-run wizard polls it before any user exists"},
	{Methods: post, Pattern: "/api/auth/logout", Trust: trustNone, Auth: AuthPublic, Note: "clearing a cookie needs no proof of who owned it"},

	{Methods: get, Pattern: "/api/vault/status", Auth: AuthPublic, Capability: "vault:status", Discloses: NoSecret, Note: "anonymous callers get initialized, sealed and the unseal kind only; the full status needs a session"},
	{Methods: get, Pattern: "/api/vault/pki/public-key", Auth: AuthPublic, Discloses: NoSecret, Note: "public by definition"},

	{Methods: post, Pattern: "/api/email/verify/confirm", Trust: trustNone, Auth: AuthPublic, Note: "the emailed token is the credential"},
	{Methods: post, Pattern: "/api/email/reset/send", Trust: trustNone, Auth: AuthPublic, Note: "a password reset is requested by someone who cannot log in"},
	{Methods: post, Pattern: "/api/email/verify/resend", Trust: trustNone, Auth: AuthPublic, Note: "an unverified account cannot log in; rate-limited per IP and answers the same for every address"},
	{Methods: post, Pattern: "/api/email/reset/confirm", Trust: trustNone, Auth: AuthPublic, Note: "the emailed token is the credential"},
	{Methods: post, Pattern: "/api/email/reset/check", Trust: trustNone, Auth: AuthPublic, Note: "Studio asks whether an emailed link is still open; it reads only, answers the same shape for every token and is rate-limited per client"},

	{Methods: get, Pattern: "/api/setup/status", Auth: AuthPublic, Discloses: NoSecret, Note: "the installer polls it before any credential exists; it answers only whether setup is complete"},
}

// platformRows are the platform-wide surfaces: they name no tenant, so a
// platform permission is the whole of their authorization.
var platformRows = []Row{
	{Methods: anyVerb, Pattern: "/mcp", Trust: trustResolves, TrustWhy: "MCP tools create and deploy apps and functions; each tool resolves the owner (P4 test)", Auth: AuthHandlerSession, Owner: OwnerNone, Discloses: NoSecret,
		Note: "MCP for coding tools (EXC-544): takes only a personal access token in the Authorization header; every tool is an in-process request through this table's own routes with that token, narrowed by read_only and project, so a secret read stays behind its own row"},
	{Methods: get, Pattern: "/api/capacity", Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret, Note: "cluster CPU and memory, platform-wide tier counts and runtime errors; no tenant needs them (EXC-761)"},
	{Methods: post, Pattern: "/api/email/verify/send", Trust: trustNone, Auth: AuthSession, Action: authz.SelfVerifyEmail, Owner: OwnerNone, Note: "mails only the caller's own verified-address flow, so a read-only token may not trigger a send"},
	{Methods: get, Pattern: "/api/tiers/", Auth: AuthSession, Action: authz.CatalogGet, Owner: OwnerNone, Discloses: NoSecret, Note: "tier specs feed the provision page's selector; editing lives under /api/admin/tiers"},
	{Methods: get, Pattern: "/api/postgres/catalog", Auth: AuthSession, Action: authz.CatalogGet, Owner: OwnerNone, Discloses: NoSecret, Note: "the supported PostgreSQL majors and their DocumentDB availability; the create-project form reads it instead of carrying its own copy"},
	{Methods: get, Pattern: "/api/mysql/catalog", Auth: AuthSession, Action: authz.CatalogGet, Owner: OwnerNone, Discloses: NoSecret, Note: "the MySQL versions a project may be created on (ADR 0041); dark until the mysql feature is on"},
	{Methods: get, Pattern: "/api/alerts/", Auth: AuthSession, Action: authz.MonitoringListAlerts, Owner: OwnerNone, Discloses: NoSecret, Note: "the handler scopes the list to the caller's own projects; PermViewAny sees every tenant's"},
	{Methods: get, Pattern: "/api/alerts/history", Auth: AuthSession, Action: authz.MonitoringListAlerts, Owner: OwnerNone, Discloses: NoSecret, Note: "scoped like the active list"},

	{Methods: get, Pattern: "/api/parameter-groups/", Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret, Note: "cluster-wide configuration no tenant-facing surface reads"},
	{Methods: get, Pattern: parameterGroupRoute, Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret},
	{Methods: post, Pattern: "/api/parameter-groups/", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSetup, Permission: permManageSetup, Owner: OwnerPlatformRole, Unrestricted: true, Note: "parameter groups are cluster-wide configuration"},
	{Methods: put, Pattern: parameterGroupRoute, Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSetup, Permission: permManageSetup, Owner: OwnerPlatformRole, Unrestricted: true},
	{Methods: del, Pattern: parameterGroupRoute, Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSetup, Permission: permManageSetup, Owner: OwnerPlatformRole, Unrestricted: true},

	{Methods: get, Pattern: "/api/auth/me", Auth: AuthSession, Action: authz.SelfGet, Owner: OwnerNone, Capability: "self:read", Discloses: NoSecret, Note: "every credential may read its own identity"},
	{Methods: get, Pattern: "/api/auth/users/", Auth: AuthSession, Action: authz.PlatformManageUsers, Permission: permManageUsers, Owner: OwnerPlatformRole, Discloses: NoSecret},
	{Methods: post, Pattern: "/api/auth/users/", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageUsers, Permission: permManageUsers, Owner: OwnerPlatformRole, Unrestricted: true},
	{Methods: del, Pattern: "/api/auth/users/{userId}", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageUsers, Permission: permManageUsers, Owner: OwnerPlatformRole, Unrestricted: true, Note: "through the account-deletion service with no grace for the account: credentials end now, projects of orgs it owned alone get the project grace, the account goes once they are gone; an owner of an org with other members is refused with 409 (EXC-989)"},
	{Methods: post, Pattern: "/api/auth/users/{userId}/mfa/reset", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageUsers, SessionOnly: true, Permission: permManageUsers, Owner: OwnerPlatformRole, Unrestricted: true, Note: "an admin clears another account's two-step sign-in (EXC-14); never the admin's own; audited"},
	{Methods: post, Pattern: "/api/auth/users/{userId}/verify-email", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageUsers, Permission: permManageUsers, Owner: OwnerPlatformRole, Unrestricted: true, Note: "an admin vouches for an address when no mail can be sent; audited"},

	{Methods: get, Pattern: "/api/auth/mfa/", Auth: AuthSession, Action: authz.SelfManageMFA, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "whether the caller's own account has two-step sign-in on (EXC-14); a signed-in session only, an API token is refused"},
	{Methods: post, Pattern: "/api/auth/mfa/enroll", Trust: trustNone, Auth: AuthSession, Action: authz.SelfManageMFA, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "starts the caller's own two-step set-up and shows the secret once; a signed-in session only, an API token is refused"},
	{Methods: post, Pattern: "/api/auth/mfa/enroll/confirm", Trust: trustNone, Auth: AuthSession, Action: authz.SelfManageMFA, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "the first code turns it on and shows the recovery codes once; a signed-in session only"},
	{Methods: post, Pattern: "/api/auth/mfa/disable", Trust: trustNone, Auth: AuthSession, Action: authz.SelfManageMFA, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "needs a current code or a recovery code; locks after repeated failures; audited; a signed-in session only"},
	{Methods: get, Pattern: "/api/auth/tokens/", Auth: AuthSession, Action: authz.SelfListKeys, Owner: OwnerTokenSubject, Discloses: NoSecret, Note: "lists only the caller's own personal access tokens; sessions and service tokens never appear"},
	{Methods: post, Pattern: "/api/auth/tokens/", Trust: trustNone, Bootstrap: true, Auth: AuthSession, Action: authz.SelfCreateKey, Owner: OwnerTokenSubject, Note: "a narrowed PAT may only mint a subset of its own scopes; 20 mints per user per hour; audited; the new credential is an access key (EXCK id plus a secret shown once, which must expire)"},
	{Methods: del, Pattern: "/api/auth/tokens/{tokenHash}", Trust: trustNone, Bootstrap: true, Auth: AuthSession, Action: authz.SelfRevokeKey, Owner: OwnerTokenSubject},
	{Methods: post, Pattern: "/api/auth/tokens/{tokenHash}/expire", Trust: trustNone, Bootstrap: true, Auth: AuthSession, Action: authz.SelfRevokeKey, Owner: OwnerTokenSubject, Note: "only ever ends a token sooner, never later, never revokes: 1 s to 2 h from now for a legacy token (the rotation job's way to retire an old service token after its consumers switched), 1 s to 365 d for an access key (to expire a key early)"},
	{Methods: post, Pattern: "/api/auth/tokens/{tokenHash}/rotate", Trust: trustNone, Bootstrap: true, Auth: AuthSession, Action: authz.SelfRotateKey, Owner: OwnerTokenSubject},

	{Methods: get, Pattern: "/api/admin/projects", Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/admin/console/overview", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "admin console: sign-up domains, suspended and failed accounts across every tenant; platform_admin only"},
	{Methods: get, Pattern: "/api/admin/console/users", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "admin console: every account's email and last sign-in address; platform_admin only, no credential or hash is ever returned"},
	{Methods: patch, Pattern: "/api/admin/console/orgs/{orgId}/tier", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformSetOrgPlan, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "session only; a written reason is required and audited"},
	{Methods: get, Pattern: "/api/admin/analytics/users", Auth: AuthSession, Action: authz.PlatformReadConsole, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "admin analytics (EXC-898): sign-up counts, funnel and sign-up domains of customers; no address list; platform_admin session only, anyone else gets the unmounted route's 404, and so does everyone"},
	{Methods: get, Pattern: "/api/admin/analytics/abuse", Auth: AuthSession, Action: authz.PlatformReadConsole, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "admin analytics (EXC-898): refused deploys and the accounts behind them, by address; no credential; platform_admin session only, anyone else gets the unmounted route's 404, and so does everyone"},
	{Methods: get, Pattern: "/api/admin/analytics/traffic", Auth: AuthSession, Action: authz.PlatformReadConsole, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "admin analytics (EXC-898): peak database connections, API requests and app egress per day, summed over projects; platform_admin session only, anyone else gets the unmounted route's 404, and so does everyone"},
	{Methods: get, Pattern: "/api/admin/analytics/storage", Auth: AuthSession, Action: authz.PlatformReadConsole, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "admin analytics (EXC-898): database, object and backup storage (sizes and counts only); platform_admin session only, anyone else gets the unmounted route's 404, and so does everyone"},
	{Methods: get, Pattern: "/api/admin/analytics/credits", Auth: AuthSession, Action: authz.PlatformReadConsole, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "admin analytics (EXC-866): free orgs at $0, with credit, and what credit paused (counts only); platform_admin session only, anyone else gets the unmounted route's 404, and so does everyone"},
	{Methods: get, Pattern: "/api/admin/queue/", Auth: AuthSession, Action: authz.PlatformReadConsole, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "the queue of projects' jobs (EXC-1479): ids, steps and times, no data of a job; platform_admin session only, anyone else gets the unmounted route's 404"},
	{Methods: post, Pattern: "/api/admin/queue/accept", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageQueue, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Note: "lets the stopped queue go on when it is still what staff saw; a written reason required, audited first; the queue of projects' jobs (EXC-1479): ids, steps and times, no data of a job; platform_admin session only, anyone else gets the unmounted route's 404"},
	{Methods: post, Pattern: "/api/admin/queue/{projectId}/hold", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageQueue, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Note: "holds a project's job until staff let it go; a written reason required, audited first; the queue of projects' jobs (EXC-1479): ids, steps and times, no data of a job; platform_admin session only, anyone else gets the unmounted route's 404"},
	{Methods: post, Pattern: "/api/admin/queue/{projectId}/start", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageQueue, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Note: "lets a held or resting job go on, never before its day; a written reason required, audited first; the queue of projects' jobs (EXC-1479): ids, steps and times, no data of a job; platform_admin session only, anyone else gets the unmounted route's 404"},
	{Methods: get, Pattern: "/api/admin/network/attacks", Auth: AuthSession, Action: authz.PlatformReadConsole, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "attack view (EXC-924): per database, the source addresses behind dropped flows, SYNs and failed logins, read from Loki; no credential; platform_admin session only, anyone else gets the unmounted route's 404, and so does everyone"},
	{Methods: get, Pattern: "/api/admin/db-isolation/", Auth: AuthSession, Action: authz.PlatformReadConsole, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "database isolation (EXC-921): whether isolate can run here and which databases are isolated; platform_admin session only, anyone else gets the unmounted route's 404, and so does everyone"},
	{Methods: post, Pattern: "/api/admin/db-isolation/{projectId}/isolate", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformIsolateDatabase, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Note: "moves a database under attack to the quarantine address and points its name there, both read back before success; by hand only, a written reason required, audited; platform_admin session only, anyone else gets what an unmounted POST gets (404, or a read-only token's scope refusal, which comes first), and everyone gets that"},
	{Methods: post, Pattern: "/api/admin/db-isolation/{projectId}/restore", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformIsolateDatabase, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Note: "moves an isolated database back to the shared address and removes its record, both read back before success; a written reason required, audited; platform_admin session only, answered like an unmounted POST to anyone else and to everyone"},
	{Methods: get, Pattern: "/api/admin/attention/suspensions", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "needs-attention card (EXC-898): accounts suspended in the last day by address and reason, paged by cursor; platform_admin session only"},
	{Methods: get, Pattern: "/api/admin/attention/exec-disks", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "apps whose running container still mounts its disk executable (EXC-844), count and list, so the noexec rollout can be seen reaching 0; unmounted where the runtime does not mount noexec"},
	{Methods: get, Pattern: "/api/admin/attention/failed-projects", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "needs-attention card (EXC-898): failed projects with their owner's address, paged by cursor; platform_admin session only"},
	{Methods: get, Pattern: "/api/admin/attention/stuck-containers", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "needs-attention card (EXC-943): containers marked DELETED that apps or sites still hold, with the org each keeps from being deleted and the counts held; no address or secret; platform_admin session only"},
	{Methods: get, Pattern: "/api/admin/tenant-containers/net-raw", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "single host (EXC-683): the tenant containers, by name and whether they run, that still hold NET_RAW; read from the engine, no credential; platform_admin session only"},
	{Methods: post, Pattern: "/api/admin/tenant-containers/net-raw/recreate", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformRecreateTenantContainers, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "single host (EXC-683): restarts one listed tenant container on the same data without NET_RAW, as a platform admin asks; one at a time, undone on any failure; never run by the platform on its own"},
	{Methods: get, Pattern: "/api/admin/behaviour/reviews", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "behaviour review (EXC-844): open, dismissed or actioned findings with the owner's address and numeric evidence, optionally only untriaged ones; platform_admin session only until a read-only capability exists (EXC-756)"},
	{Methods: get, Pattern: "/api/admin/signing-key/status", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "signing key rotation (EXC-17): key ids and times of the current, staged and previous token-signing keys; never key material; platform_admin session only"},
	{Methods: post, Pattern: "/api/admin/signing-key/stage", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSigningKeys, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "publishes a new token-signing key without signing with it; refused while auth does not serve the current key id; audit line with the actor"},
	{Methods: post, Pattern: "/api/admin/signing-key/promote", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSigningKeys, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "makes the staged key sign and keeps the old one to verify; refused before the publish window, while the previous key may have live tokens, or while auth does not serve the staged key id"},
	{Methods: post, Pattern: "/api/admin/signing-key/retire", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSigningKeys, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "drops the previous key once every access token it signed has expired"},
	{Methods: post, Pattern: "/api/admin/signing-key/mirror-legacy", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSigningKeys, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "repairs the legacy key leaves old readers use from the ring's current key, after a rotation that wrote the ring but not the leaves; audited"},
	{Methods: post, Pattern: "/api/admin/signing-key/emergency", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSigningKeys, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "replaces the token-signing key at once and drops every other: all access tokens stop verifying and clients refresh; needs a written confirmation"},
	{Methods: post, Pattern: "/api/admin/behaviour/reviews/dismiss", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformDismissBehaviourReview, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "closes the listed open reviews all or none and mutes their keys; a written reason is required; writes an append-only review event and an audit row for each; stops or limits nothing"},
	{Methods: get, Pattern: "/api/admin/triage/queue", Auth: AuthSession, Owner: OwnerNone, Capability: "triage:read", ServiceOnly: true, Discloses: NoSecret, Note: "abuse triage agent (EXC-756): open reviews without a report, ids and numbers only; unmounted while behaviour review is off; a session is refused"},
	{Methods: get, Pattern: "/api/admin/triage/reviews/{id}/context", Auth: AuthSession, Owner: OwnerNone, Capability: "triage:read", ServiceOnly: true, Discloses: NoSecret, Note: "abuse triage agent: one review's numbers, app image name, ports and variable names; never an id, an address or a value"},
	{Methods: post, Pattern: "/api/admin/triage/reviews/{id}/report", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Capability: "triage:write", ServiceOnly: true, Note: "abuse triage agent: stores one report and a note on the review; never changes the review's status; 1,000 reports a day"},
	{Methods: post, Pattern: "/api/admin/triage/runs", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Capability: "triage:write", ServiceOnly: true, Note: "abuse triage agent: one heartbeat per run, so a silent agent is seen"},
	{Methods: get, Pattern: "/api/admin/audit/", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "admin audit log (EXC-856): who did what to what, keyset-paged, details cut short, tenants' MCP tool calls left out; platform_admin session only, anyone else gets the unmounted route's 404"},
	{Methods: get, Pattern: "/api/admin/accounts/{userId}", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, HiddenFromOthers: true, Discloses: NoSecret, Note: "admin account page (EXC-856): profile, trust, orgs, projects, suspension history, sign-in providers, recent audit; no hash or token; platform_admin session only, anyone else gets the unmounted route's 404"},
	{Methods: post, Pattern: "/api/admin/console/orgs/{orgId}/credits", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformGrantCredits, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "session only; a current two-step code in the body (403 when missing, wrong or used); unmounted while credits are off; a written reason of 8 to 500 characters, an Idempotency-Key and a cap per action; the audit row is written in the ledger's own transaction (EXC-866)"},
	{Methods: post, Pattern: "/api/admin/console/credits/bulk-grants/preview", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "counts the orgs a bulk credit grant would reach and lists the first rows with owner addresses; changes nothing; unmounted while credits are off (EXC-1006)"},
	{Methods: post, Pattern: "/api/admin/console/credits/bulk-grants", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformGrantCredits, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "session only; a current two-step code in the body (403 when missing, wrong or used); one grant per org per campaign, pending until the owner accepts the credit terms; one audit row per campaign; unmounted while credits are off (EXC-1006)"},
	{Methods: get, Pattern: "/api/admin/console/credits/bulk-grants", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "campaigns with applied and pending totals; unmounted while credits are off (EXC-1006)"},
	{Methods: post, Pattern: "/api/credits/terms", Trust: trustNone, Auth: AuthSession, Action: authz.SelfAcceptTerms, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "the caller accepts the current credit terms for themselves; session only; unmounted while credits are off (EXC-866)"},
	{Methods: get, Pattern: "/api/admin/console/orgs", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/admin/console/projects/{projectId}", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "admin console: owner, database, apps and their running state; no connection string or secret"},
	{Methods: post, Pattern: "/api/admin/console/users/{userId}/suspend", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformSuspendUser, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "blocks the account, stops its apps, audited; refuses platform accounts and the caller's own"},
	{Methods: post, Pattern: "/api/admin/console/users/{userId}/unsuspend", Trust: trustExempt, TrustWhy: whyNeverRefusedForTrust, Auth: AuthSession, Action: authz.PlatformSuspendUser, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "reactivates the account and resumes what the suspension stopped, audited"},
	{Methods: get, Pattern: "/api/admin/console/notices", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "Studio notice banner (EXC-950): the recent notices with the id of the admin who posted each; platform_admin only"},
	{Methods: post, Pattern: "/api/admin/console/notices", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageNotices, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "posts a notice of at most 280 characters, an https link only, ending within 30 days; replaces the open one; audited"},
	{Methods: post, Pattern: "/api/admin/console/notices/{noticeId}/end", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageNotices, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Note: "ends the open notice now; audited"},
	{Methods: get, Pattern: "/api/notices/active", Auth: AuthSession, Action: authz.CatalogGet, Owner: OwnerNone, Discloses: NoSecret, Note: "Studio notice banner (EXC-950): the open notice's id, text, level, link and end only, for any signed-in user; cached for seconds"},
	{Methods: get, Pattern: "/api/admin/logs", Auth: AuthSession, Action: authz.PlatformReadHostLogs, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: Secret},
	{Methods: del, Pattern: "/api/admin/projects/{projectId}", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformDeleteProject, Permission: permDelete, Owner: OwnerPlatformRole, Unrestricted: true, Note: "cross-tenant force drop; a non-admin is refused before the project id is looked at, and a narrowed PAT may not destroy a tenant it was never scoped to"},
	{Methods: post, Pattern: "/api/admin/projects/{projectId}/finish-teardown", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformDeleteProject, Permission: permDelete, Owner: OwnerPlatformRole, Unrestricted: true, Note: "removes the apps and sites a container marked DELETED still holds through their normal teardown, then lets the sweep remove it; a written reason is required, the action is audited, and a narrowed PAT may not reach another tenant's services"},
	{Methods: del, Pattern: "/api/admin/orgs/{orgId}", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformDeleteOrg, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true},
	{Methods: get, Pattern: "/api/admin/tiers/", Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/admin/storage", Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret, Note: "the platform storage budget: capacity, the share volumes may take and what they reserve; no tenant names"},
	{Methods: put, Pattern: "/api/admin/tiers/{tier}", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSetup, Permission: permManageSetup, Owner: OwnerPlatformRole, Unrestricted: true},
	{Methods: get, Pattern: "/api/admin/monitoring/host", Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret, Note: "a single host's CPU, memory, disk, network, load and temperatures (EXC-670)"},
	{Methods: get, Pattern: "/api/admin/monitoring/containers", Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret, Note: "every container's newest minute, platform and tenant"},
	{Methods: get, Pattern: "/api/admin/monitoring/containers/{name}", Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/admin/monitoring/alert-settings", Auth: AuthSession, Action: authz.PlatformReadOperations, Permission: permViewAny, Owner: OwnerPlatformRole, Discloses: NoSecret, Note: "the webhook is shown by its host only; the URL is in the vault"},
	{Methods: put, Pattern: "/api/admin/monitoring/alert-settings", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSetup, Permission: permManageSetup, Owner: OwnerPlatformRole, Unrestricted: true, Note: "the webhook is checked as a public https URL and dialled through the public-address guard; audited without it"},
	{Methods: post, Pattern: "/api/admin/monitoring/alert-settings/test", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSetup, Permission: permManageSetup, Owner: OwnerPlatformRole, Unrestricted: true, Note: "sends one test notice to the saved channels"},
	{Methods: get, Pattern: "/api/admin/service-accounts/", Auth: AuthSession, Action: authz.PlatformManageServiceAccounts, Permission: permManageUsers, Owner: OwnerPlatformRole, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/admin/sso-providers/", Auth: AuthSession, Action: authz.PlatformManageSSOProviders, Permission: permManageUsers, Owner: OwnerPlatformRole, Discloses: NoSecret, Note: "client secrets are reported as set or not, never returned"},
	{Methods: put, Pattern: "/api/admin/sso-providers/{provider}", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageSSOProviders, Permission: permManageUsers, Owner: OwnerPlatformRole, Unrestricted: true, Note: "the OAuth client decides who can sign in to Studio; audited without the secret"},
	{Methods: get, Pattern: "/api/admin/service-accounts/{name}/tokens", Bootstrap: true, Auth: AuthSession, Action: authz.PlatformManageServiceAccounts, Permission: permManageUsers, Owner: OwnerPlatformRole, Discloses: NoSecret},
	{Methods: post, Pattern: "/api/admin/service-accounts/", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageServiceAccounts, Permission: permManageUsers, Owner: OwnerPlatformRole, Unrestricted: true, Bootstrap: true, Note: "minting a service credential from a narrowed PAT would launder it into a wider one"},
	{Methods: del, Pattern: "/api/admin/service-accounts/{name}", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageServiceAccounts, Permission: permManageUsers, Owner: OwnerPlatformRole, Unrestricted: true},
}

// vaultRows guard the platform's key material. Reads are open to the service
// principals that need one named secret; everything that creates, destroys or
// overwrites key material additionally refuses any narrowed PAT, so a
// project-bound credential can never reach platform-wide authority.
var vaultRows = []Row{
	{Methods: post, Pattern: "/api/vault/init", Trust: trustNone, Bootstrap: true, Auth: AuthSession, Action: authz.PlatformManageVault, Permission: permCredentials, Owner: OwnerPlatformRole, Unrestricted: true, Note: "returns the unseal shares"},
	{Methods: post, Pattern: "/api/vault/unseal", Trust: trustNone, Bootstrap: true, Auth: AuthSession, Action: authz.PlatformManageVault, Permission: permCredentials, Owner: OwnerPlatformRole, Unrestricted: true},
	{Methods: post, Pattern: "/api/vault/seal", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageVault, Permission: permCredentials, Owner: OwnerPlatformRole, Unrestricted: true},
	{Methods: post, Pattern: "/api/vault/rekey", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageVault, Permission: permCredentials, Owner: OwnerPlatformRole, Unrestricted: true},
	{Methods: get, Pattern: "/api/vault/secrets-list", Auth: AuthSession, Action: authz.PlatformManageVault, Permission: permCredentials, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "a prefix spanning projects inventories every tenant; a prefix naming one is bound to it like any other project read"},
	{Methods: del, Pattern: "/api/vault/secrets-list", Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageVault, Permission: permCredentials, Owner: OwnerPlatformRole, Unrestricted: true, Note: "deletes an entire secret prefix"},
	{Methods: get, Pattern: vaultSecretsRoute, Auth: AuthSession, Action: authz.PlatformReadVaultSecret, Permission: permCredentials, Owner: OwnerPlatformRole, Capability: "vault:read:<secret path>", Discloses: Secret, Note: "the capability's selector names the one secret the service may read; a human caller is additionally bound to the project the path names, and every read is audited"},
	{Methods: put, Pattern: vaultSecretsRoute, Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageVault, Permission: permCredentials, Owner: OwnerPlatformRole, Unrestricted: true},
	{Methods: del, Pattern: vaultSecretsRoute, Trust: trustNone, Auth: AuthSession, Action: authz.PlatformManageVault, Permission: permCredentials, Owner: OwnerPlatformRole, Unrestricted: true},
}

// orgRows are the team surfaces. Reads bind to membership and hide the org
// behind a 404; writes require the org admin rung, owner for deleting the org.
var orgRows = []Row{
	{Methods: get, Pattern: "/api/orgs/", Auth: AuthSession, Action: authz.SelfListOrgs, Owner: OwnerNone, Discloses: NoSecret, Note: "lists only the caller's own orgs"},
	{Methods: post, Pattern: "/api/orgs/", Trust: trustNone, Auth: AuthSession, Action: authz.SelfCreateOrg, Owner: OwnerNone, Unrestricted: true, Note: "cloud only; the creator becomes its owner"},
	{Methods: post, Pattern: "/api/orgs/invites/accept", Trust: trustNone, Auth: AuthSession, Action: authz.SelfAcceptInvite, Owner: OwnerNone, Unrestricted: true, Note: "the one-time invite token is the credential; it joins only the org it names"},
	{Methods: get, Pattern: orgRoute, Auth: AuthSession, Action: authz.OrgGet, Param: ParamOrg, Owner: OwnerOrgMembership, Discloses: NoSecret},
	{Methods: patch, Pattern: orgRoute, Trust: trustNone, Auth: AuthSession, Action: authz.OrgUpdate, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin},
	{Methods: del, Pattern: orgRoute, Trust: trustNone, Auth: AuthSession, Action: authz.OrgDelete, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleOwner, Note: "cloud only"},
	{Methods: post, Pattern: "/api/orgs/{orgId}/transfer-ownership", Trust: trustNone, Auth: AuthSession, Action: authz.OrgTransferOwnership, Param: ParamOrg, Owner: OwnerOrgMembership, SessionOnly: true, Unrestricted: true, MinRole: roleOwner, Note: "makes another active member the org's accountable owner and an Owner; only the accountable owner, with the password again and the second step when on; audited and both people mailed (EXC-989)"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/plan-budget", Auth: AuthSession, Action: authz.BillingGet, Param: ParamOrg, Owner: OwnerOrgMembership, Discloses: NoSecret, Note: "the plan's CPU/RAM/disk budget, what each service holds and what is left; any member; unmounted while planbudget is off (EXC-901)"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/credits/", Auth: AuthSession, Action: authz.BillingGet, Param: ParamOrg, Owner: OwnerOrgMembership, Discloses: NoSecret, Note: "balance, lots and recent entries; any member; unmounted while credits are off (EXC-866)"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/credits/entries", Auth: AuthSession, Action: authz.BillingGet, Param: ParamOrg, Owner: OwnerOrgMembership, Discloses: NoSecret, Note: "paged ledger; any member; unmounted while credits are off"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/credits/statement", Auth: AuthSession, Action: authz.BillingGet, Param: ParamOrg, Owner: OwnerOrgMembership, Discloses: NoSecret, Note: "one UTC month as JSON or CSV; any member; unmounted while credits are off"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/my-access", Auth: AuthSession, Action: authz.OrgGet, Param: ParamOrg, Owner: OwnerOrgMembership, Discloses: NoSecret, Note: "which org actions the caller may do, answered by the same check each route applies; any member, a non-member gets a 404 (EXC-570)"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/invites", Auth: AuthSession, Action: authz.IAMListMembers, Param: ParamOrg, Owner: OwnerOrgMembership, Discloses: NoSecret},
	{Methods: del, Pattern: "/api/orgs/{orgId}/invites/{inviteId}", Trust: trustNone, Auth: AuthSession, Action: authz.IAMInviteMember, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, Note: "takes back a sent invite; its link stops at once; an id the org does not hold is 404"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/members/", Auth: AuthSession, Action: authz.IAMListMembers, Param: ParamOrg, Owner: OwnerOrgMembership, Discloses: NoSecret},
	{Methods: post, Pattern: "/api/orgs/{orgId}/members/", Trust: trustNone, Auth: AuthSession, Action: authz.IAMInviteMember, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin},
	{Methods: patch, Pattern: "/api/orgs/{orgId}/members/{userId}", Trust: trustNone, Auth: AuthSession, Action: authz.IAMUpdateMember, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin},
	{Methods: del, Pattern: "/api/orgs/{orgId}/members/{userId}", Trust: trustNone, Auth: AuthSession, Action: authz.IAMRemoveMember, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, OwnParam: "userId", Note: "removes a member; any member may name themself, which is leaving; the accountable owner cannot"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/projects/{projectId}/members/", Auth: AuthSession, Action: authz.IAMListMembers, Param: ParamOrg, Owner: OwnerOrgMembership, Discloses: NoSecret, Note: "{projectId} must belong to {orgId}; this route does not run RequireProjectAccess"},
	{Methods: post, Pattern: "/api/orgs/{orgId}/projects/{projectId}/members/", Trust: trustNone, Auth: AuthSession, Action: authz.IAMManageProjectMembers, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, Note: noteProjectInOrg},
	{Methods: patch, Pattern: "/api/orgs/{orgId}/projects/{projectId}/members/{userId}", Trust: trustNone, Auth: AuthSession, Action: authz.IAMManageProjectMembers, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, Note: noteProjectInOrg},
	{Methods: del, Pattern: "/api/orgs/{orgId}/projects/{projectId}/members/{userId}", Trust: trustNone, Auth: AuthSession, Action: authz.IAMManageProjectMembers, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, Note: noteProjectInOrg},
}

const (
	// orgRoute is the one path the rows on an organisation itself share.
	orgRoute = "/api/orgs/{orgId}/"
	// noteProjectInOrg is the check every project-member write repeats.
	noteProjectInOrg = "{projectId} must belong to {orgId}"
)
