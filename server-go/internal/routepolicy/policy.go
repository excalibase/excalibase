// Package routepolicy is the control plane's route authorization table: one
// declarative row per mounted method + path pattern, stating who may call it
// and what resolves their right to the resource named in the path.
//
// It exists because the authorization bugs this platform has shipped were
// ABSENCES — a mount that enforced org membership but forgot the minimum role,
// a guard bound above the {projectId} segment where it is a silent no-op. No
// diff review surfaces a check that was never written. A table does: the
// coverage test in cmd/server walks the real router and fails when a mounted
// route has no row here, when a row here matches no mounted route, and when
// driving the real router with synthetic principals contradicts what the row
// declares.
//
// # The role ladder
//
// Every project-scoped route sits on one of three rungs. Adding a route means
// picking the rung it belongs to, and the rung is decided by what the call can
// destroy or disclose — never by which handler happens to own it.
//
//	viewer     Reads only. Project status and logs, metrics, performance,
//	           project info, schema browsing, listing buckets and objects,
//	           minting a download URL, listing realtime tables, alerts.
//
//	developer  Data-plane authoring: everything that changes what the tenant's
//	           database or its edge serves, and is undone by authoring it back.
//	           Schema DDL, /query and row writes, migrations, RLS and column
//	           policies, table grants, edge functions (deploy, secrets, egress),
//	           the browser-origin allowlist, auth settings, realtime publication
//	           membership, and storage buckets and objects. A bucket is a
//	           container inside the project the way a table is: dropping one
//	           sits on the same rung as DROP TABLE, not with project teardown.
//
//	admin      Project lifecycle and credentials — the operations a tenant
//	           cannot author their way back out of. Delete the project, read or
//	           rotate its database credentials, deletion protection, pause and
//	           resume, backups and restores, backup purge, full-database
//	           snapshots (a snapshot is a whole-database exfil).
//
//	owner      Only org deletion; everything else admin covers.
//
// Org-scoped routes read on membership and write on the org admin rung.
// Platform-wide routes (users, service accounts, tier configs, parameter
// groups, vault) carry a platform permission instead of an
// org role, and the credential-minting and key-material routes additionally
// refuse any narrowed PAT.
package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// AuthClass names how a route establishes who is calling.
type AuthClass string

const (
	// AuthPublic takes no credential at all.
	AuthPublic AuthClass = "public"
	// AuthSession is auth.RequireAuth: a studio session or a PAT, with the
	// token's scopes enforced against the request method.
	AuthSession AuthClass = "session-or-token"
	// AuthHandlerSession is a route whose handler reads the authenticated
	// user itself without auth.RequireAuth above it — so an unauthenticated
	// caller is refused but the token's scopes are NOT checked.
	AuthHandlerSession AuthClass = "handler-session"
	// AuthRuntimeToken is the X-Excalibase-Runtime-Token shared secret,
	// derived per project so a token minted for one project cannot act on
	// another.
	AuthRuntimeToken AuthClass = "runtime-token"
	// AuthFunctionJWT is an end-user JWT whose audience must name the
	// project in the path.
	AuthFunctionJWT AuthClass = "function-jwt"
	// AuthForwarderToken is the log-forwarder pod's shared token (EXC-658),
	// held by no studio caller or service principal.
	AuthForwarderToken AuthClass = "forwarder-token"
	// AuthRegistryPull is a project's internal-registry pull credential, which
	// containerd on a node presents to the token realm (EXC-540); no studio caller holds one.
	AuthRegistryPull AuthClass = "registry-pull-credential"
	// AuthWakerToken is the waker's projected service account token, checked
	// by a TokenReview; its pod's server is the only server it reaches (EXC-995).
	AuthWakerToken AuthClass = "waker-token"
)

// Owner names what resolves the caller's right to the resource in the path.
type Owner string

const (
	// OwnerNone is a route that names no tenant resource.
	OwnerNone Owner = ""
	// OwnerProjectAccess is middleware.RequireProjectAccess, which binds
	// {projectId} to the caller and answers 404 for anything they may not see.
	OwnerProjectAccess Owner = "middleware.RequireProjectAccess"
	// OwnerOrgMembership is handler.OrgHandler resolving {orgId} against the
	// caller's membership (and {projectId} against the org, where present).
	OwnerOrgMembership Owner = "handler.OrgHandler org membership"
	// OwnerPlatformRole is auth.RequirePermission alone: the resource is
	// platform-wide and has no tenant to bind to.
	OwnerPlatformRole Owner = "auth.RequirePermission"
	// OwnerTokenSubject is handler.AuthHandler.tokenForCaller: the token named
	// by {tokenHash} must belong to the caller.
	OwnerTokenSubject Owner = "handler.AuthHandler.tokenForCaller"
	// OwnerRuntimeSecret is the per-project derived runtime secret.
	OwnerRuntimeSecret Owner = "per-project runtime secret"
	// OwnerForwarderToken is the forwarder's token; each batch carries the
	// project it was read for, chosen by provisioning, never by the caller.
	OwnerForwarderToken Owner = "log-forwarder token"
	// OwnerPullCredential is the credential's own project: the token grants pull on that project's repositories only.
	OwnerPullCredential Owner = "pull credential's project"
	// OwnerWakerServer is the server the waker's token names: it reaches only that server's ports.
	OwnerWakerServer Owner = "waker token's server"
	// OwnerFunctionAudience is the JWT audience claim naming the project.
	OwnerFunctionAudience Owner = "JWT aud names the project"
	// OwnerBucketVisibility is the bucket's own public flag.
	OwnerBucketVisibility Owner = "bucket public flag"
	// OwnerSignedLink is the link's own token: an HMAC over the operation,
	// project, bucket id, key or upload id and expiry, checked in constant time.
	OwnerSignedLink Owner = "storagesvc.LinkSigner token"
	// OwnerBucketAccess is a project JWT plus the bucket's access rule for
	// the token's role (EXC-560).
	OwnerBucketAccess Owner = "JWT aud names the project; bucket access rule for its role"
)

// Disclosure is whether a read hands back material — a password, a key, a
// secret value — that would let its holder act beyond what the read grants.
type Disclosure string

const (
	// NoSecret is a read whose answer grants nothing beyond itself.
	NoSecret Disclosure = "no-secret"
	// Secret is a read that returns credential or secret material.
	// auth.RequireWriteCapableForSecrets refuses a write-less PAT on it,
	// whatever the method: a read-only token must stay read-only (EXC-543).
	Secret Disclosure = "secret"
)

// Path parameters that name a tenant.
const (
	ParamNone    = ""
	ParamProject = "projectId"
	ParamOrg     = "orgId"
)

// Row is one route's authorization contract. Reads and writes on the same
// pattern are separate rows whenever their requirements differ.
// TrustClass is how a route relates to the owner's trust.
type TrustClass string

const (
	// trustResolves: the route resolves the owner's trust before it renders or changes anything.
	trustResolves TrustClass = "resolves"
	// trustExempt: the route is never refused for trust.
	trustExempt TrustClass = "exempt"
	// trustNone: the route has nothing to do with what an owner's workloads may do.
	trustNone TrustClass = "none"
)

type Row struct {
	// Trust says how a write route relates to the limited trial (EXC-899):
	// trustResolves, trustExempt or trustNone. Every row with a method other
	// than GET must set it.
	Trust TrustClass
	// TrustWhy is why a route resolves or is exempt; empty for trustNone.
	TrustWhy string
	// Methods are the HTTP methods this contract covers. MethodAll expands to
	// every method chi registers for a catch-all mount.
	Methods []string
	// Pattern is the chi route pattern exactly as chi.Walk reports it.
	Pattern string
	Auth    AuthClass
	// Action is what the caller does here, the name a policy grants. Every
	// row a person or their key may call declares one.
	Action authz.Action
	// ServiceAccount marks a route a service account may call. Without it the request is refused 403 before
	// any handler runs, so a handler that reads the user is never reached by an account that has none.
	ServiceAccount bool
	// Permission is the platform permission the mount requires, or "".
	Permission string
	// Param is the path parameter naming the tenant this route acts on.
	Param string
	Owner Owner
	// MinRole is the minimum org role, or "" when the route needs none
	// beyond whatever Owner resolves.
	MinRole string
	// BodyOrgRole is the minimum org role the handler demands in the org the
	// request body names, on a route whose path names no tenant.
	BodyOrgRole string
	// Unrestricted marks a route that refuses any narrowed PAT — a
	// scope-limited or project-bound credential is not enough.
	Unrestricted bool
	// OwnParam names the path parameter that, when it is the caller's own user id, lets any member make the
	// request whatever their policies say (leaving an organization). Token limits still apply.
	OwnParam string
	// SessionOnly marks a route that refuses every credential but a signed-in
	// Studio session: an unscoped legacy token or an admin-scoped PAT is as
	// wide as a session elsewhere and is still refused here.
	SessionOnly bool
	// Unbound marks a route that refuses a project-bound PAT but accepts an
	// unbound one with write scope (project creation: Studio makes such tokens
	// for automation). Read-only tokens are refused by the write gate already.
	Unbound bool
	// HiddenFromOthers marks a staff-only route that answers every caller but a
	// platform admin's own session as an unmounted route does (404), instead of
	// naming the permission it lacks: the route is not even confirmed to exist.
	HiddenFromOthers bool
	// Capability is the capability a platform service token may call this
	// route with, or "" when no capability token may reach it.
	Capability string
	// Bootstrap marks a route the platform-bootstrap Job's capability token
	// (svc-bootstrap) calls: it creates service principals, mints and rotates
	// their tokens and initialises the vault. Other capability tokens are
	// refused here; the handler binds the token to the principals it manages.
	Bootstrap bool
	// ServiceOnly marks a route that ONLY a capability token may call, so a
	// studio session or an ordinary PAT is refused.
	ServiceOnly bool
	// Database marks a route that works on the project's database. For a
	// project created without one it answers 409 "project has no database"
	// (middleware.RequireProjectDatabase), never a crash against a cluster
	// or credential that does not exist (EXC-426).
	Database bool
	// MySQL marks a database route that also serves a MySQL project (ADR
	// 0041). Every other database route answers a MySQL project 409 "not
	// available for MySQL projects" before its handler runs Postgres against it.
	MySQL bool
	// SiteDeployToken marks a route a site's deploy token may call for its own
	// site (EXC-620); middleware.SiteDeployTokenGate refuses it everywhere else.
	SiteDeployToken bool
	// MetricsKey marks the route a project's metrics key may call (EXC-657);
	// middleware.MetricsKeyGate refuses it everywhere else.
	MetricsKey bool
	// MySQLRefusal is why a MySQL project is refused this database route,
	// appended to the 409 so Studio and MCP can show it (EXC-619).
	MySQLRefusal string
	// Discloses is required on every row that serves a read method.
	Discloses Disclosure
	// Note records the non-obvious reason for this row's contract.
	Note string
}

// Table returns the complete route authorization table.
func Table() []Row {
	rows := make([]Row, 0, 128)
	rows = append(rows, publicRows...)
	rows = append(rows, platformRows...)
	rows = append(rows, sshKeyRows...)
	rows = append(rows, accountDeleteRows...)
	rows = append(rows, studioAccountRows...)
	rows = append(rows, helpRows...)
	rows = append(rows, accountSecurityRows...)
	rows = append(rows, trustRows...)
	rows = append(rows, sshTunnelRows...)
	rows = append(rows, sshBastionRows...)
	rows = append(rows, orgRows...)
	rows = append(rows, iamRows...)
	rows = append(rows, vaultRows...)
	rows = append(rows, provisionRows...)
	rows = append(rows, schemaRows...)
	rows = append(rows, projectRows...)
	rows = append(rows, appRows...)
	rows = append(rows, sharedVariableRows...)
	rows = append(rows, siteRows...)
	rows = append(rows, siteBuildRows...)
	rows = append(rows, appBuildRows...)
	rows = append(rows, runtimeRows...)
	rows = append(rows, containerRows...)
	return withServiceAccountRoutes(rows)
}
