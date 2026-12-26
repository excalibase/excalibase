package routepolicy

import (
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

// Expectation is the outcome a row implies for one principal on one method.
type Expectation string

const (
	// Allow means the request must reach its handler — the gates must not
	// refuse it. What the handler then answers is not this table's business.
	Allow Expectation = "allow"
	// Deny401 is "no usable credential was presented".
	Deny401 Expectation = "401"
	// Deny403 is "the credential is understood and is not permitted".
	Deny403 Expectation = "403"
	// Deny404 is "this tenant resource must not be confirmed to exist".
	Deny404 Expectation = "404"
	// Unasserted marks a cell this matrix deliberately does not drive —
	// the route authenticates against a credential it does not mint. The
	// coverage test reports these rather than asserting them.
	Unasserted Expectation = "unasserted"
)

// Principal is a synthetic caller the matrix drives the real router with.
type Principal struct {
	Name string
	// Anonymous carries no credential at all.
	Anonymous bool
	// OrgRole is the caller's role in the org that owns the tenant named in
	// the path; "" means they are not a member of it.
	OrgRole string
	// PlatformAdmin holds every platform permission and bypasses org roles.
	PlatformAdmin bool
	// ReadOnly is a token whose scopes permit no mutating method.
	ReadOnly bool
	// NonSession is a credential that is not a signed-in Studio session: an
	// unscoped legacy token or an admin-scoped PAT. It is no narrower than a
	// session on any route, yet a session-only route refuses it.
	NonSession bool
	// Restricted is any narrowed PAT — scope-limited or project-bound.
	Restricted bool
	// ForeignProject is a PAT bound to a project other than the one in the
	// path, which may never leave its binding.
	ForeignProject bool
	// BoundSameProject is a PAT bound to the project the path names.
	BoundSameProject bool
	// ServiceAccount is a service account's key. It has no user; a route answers it only where its row says
	// ServiceAccount, and public routes answer it as anyone.
	ServiceAccount bool
	// Capabilities is the permission list of a platform service token. A
	// non-empty list makes this a capability token, which is default-deny.
	Capabilities []string
	// SiteDeployToken is a site's CI deploy token for the site in the path,
	// default-deny like a capability token; past its gate it is its creator.
	SiteDeployToken bool
	// MetricsKey is a metrics key for the project in the path, default-deny
	// like a deploy token; past its gate it is its creator, read-only.
	MetricsKey bool
}

// IsBound reports whether the principal holds a project-bound PAT, whichever project.
func (p Principal) IsBound() bool { return p.ForeignProject || p.BoundSameProject }

// IsCapabilityToken reports whether the principal authenticates with a
// service capability token rather than a session or human PAT.
func (p Principal) IsCapabilityToken() bool { return len(p.Capabilities) > 0 }

// Expect returns the outcome the row implies for this principal and method.
func Expect(row Row, method string, p Principal) Expectation {
	// Preflight never reaches a route: the CORS middleware answers every
	// OPTIONS at the root, above authentication.
	if method == http.MethodOptions {
		return Unasserted
	}
	if p.ServiceAccount {
		return expectServiceAccount(row)
	}
	if p.IsCapabilityToken() {
		return expectCapabilityToken(row, p)
	}
	if p.SiteDeployToken && !row.SiteDeployToken {
		return Deny403
	}
	if p.MetricsKey && !row.MetricsKey {
		return Deny403
	}
	switch row.Auth {
	case AuthPublic:
		return Allow
	case AuthFunctionJWT:
		// An end-user JWT is minted by the project's auth service, not by the
		// platform: no studio session, PAT or service token is one. The route
		// must refuse every principal this matrix holds, whatever authority
		// that principal has over the project in the control plane.
		return Deny401
	case AuthRuntimeToken:
		// None of these principals holds the project's derived runtime
		// secret, so every one of them is refused as unauthenticated.
		return Deny401
	case AuthForwarderToken, AuthRegistryPull, AuthWakerToken:
		// Served on the in-cluster listener only: through the edge the route
		// looks unmounted to everyone.
		return Deny404
	}
	return expectSession(row, method, p)
}

// expectServiceAccount is the gate in front of every handler: only a public row, or one that says yes, is
// reached. A row that says yes is asserted by the tests that move its handler, not by this table.
func expectServiceAccount(row Row) Expectation {
	switch {
	case row.Auth == AuthPublic:
		return Allow
	case row.ServiceAccount:
		return Unasserted
	}
	return Deny403
}

// expectCapabilityToken applies the default-deny capability gate. A route the
// capability table does not name is refused whatever the owning service
// principal's platform role would otherwise permit. The allow direction needs
// the concrete selector of the request (a vault secret path, say), so it is
// left to the service-token contract test rather than asserted from a pattern.
func expectCapabilityToken(row Row, p Principal) Expectation {
	if row.Bootstrap {
		// The capability gate admits the bootstrap token; every other
		// capability token is default-denied here.
		if p.isBootstrap() {
			return Allow
		}
		return Deny403
	}
	if row.Capability == "" {
		return Deny403
	}
	return Unasserted
}

// isBootstrap reports whether the principal holds a
// service-tokens:manage permission, which only svc-bootstrap carries.
func (p Principal) isBootstrap() bool {
	for _, capability := range p.Capabilities {
		if strings.HasPrefix(capability, "service-tokens:manage:") {
			return true
		}
	}
	return false
}

// expectSession applies the gates a session or human PAT meets, in the order
// the router runs them.
func expectSession(row Row, method string, p Principal) Expectation {
	if p.Anonymous {
		return Deny401
	}
	if row.Auth == AuthHandlerSession {
		// No auth.RequireAuth above the handler, so no scope or role gate
		// beyond "someone is logged in".
		return Allow
	}
	if row.ServiceOnly {
		return Deny403
	}
	if row.Param == ParamProject && p.ForeignProject {
		return Deny404
	}
	// A hidden project route gives platform authority no reach into a customer's project.
	if row.HiddenFromOthers && platformAdminOutsider(row, p) {
		return Deny404
	}
	if row.HiddenFromOthers {
		return expectHidden(method, p)
	}
	if tokenRefused(row, method, p) {
		return Deny403
	}
	return expectAdmitted(row, p)
}

// expectAdmitted applies the gates after the credential's own limits.
func expectAdmitted(row Row, p Principal) Expectation {
	if row.SessionOnly && (p.NonSession || p.Restricted) {
		return Deny403
	}
	if namesProjectThroughOrg(row) && p.ForeignProject {
		return Deny404
	}
	if platformAdminOutsider(row, p) {
		return Deny404
	}
	if row.Discloses == Secret && p.ReadOnly && !namesTenantRole(row) {
		return Deny403
	}
	if p.PlatformAdmin {
		return Allow
	}
	if row.Permission != "" {
		return Deny403
	}
	return expectTenant(row, p)
}

// namesTenantRole is a tenant route that no platform permission stands in for: the caller meets the
// membership rung first there, and expectTenant refuses a secret to a read-only credential after it.
func namesTenantRole(row Row) bool {
	return (row.Param == ParamProject || row.Param == ParamOrg) && row.Permission == ""
}

// expectHidden is the outcome on a route only a platform admin's session may
// see: that caller reaches the handler, everyone else meets a missing route.
func expectHidden(method string, p Principal) Expectation {
	// The write-scope gate refuses a read-only token before any route is
	// matched, so a hidden write and an unmounted one answer it alike.
	if isWrite(method) && p.ReadOnly {
		return Deny403
	}
	if p.PlatformAdmin && !p.ReadOnly && !p.Restricted && !p.NonSession {
		return Allow
	}
	return Deny404
}

// tokenRefused is whether the credential's own limits keep it off the route.
func tokenRefused(row Row, method string, p Principal) bool {
	return (isWrite(method) && p.ReadOnly) || (row.Unrestricted && p.Restricted) || (row.Unbound && p.IsBound())
}

// platformAdminOutsider: platform authority does not reach a tenant's project
// or org. A human platform admin meets the membership gate like any customer,
// and only a platform route naming a permission is theirs (EXC-757).
func platformAdminOutsider(row Row, p Principal) bool {
	tenantRoute := row.Param == ParamProject || row.Param == ParamOrg
	return p.PlatformAdmin && tenantRoute && row.Permission == "" && p.OrgRole == ""
}

// expectTenant applies the org-role rung once the caller has cleared the
// token-level gates.
func expectTenant(row Row, p Principal) Expectation {
	switch row.Param {
	case ParamProject:
		if p.OrgRole == "" {
			return Deny404
		}
	case ParamOrg:
		if p.OrgRole == "" {
			return orgOutsiderExpectation(row)
		}
	default:
		return Allow
	}
	if row.Discloses == Secret && p.ReadOnly {
		return Deny403
	}
	if row.MinRole != "" && !auth.OrgRoleAtLeast(p.OrgRole, row.MinRole) {
		return Deny403
	}
	return Allow
}

// orgOutsiderExpectation is what a non-member sees on an org route: the org
// does not exist, whether they read or try to write, so the id confirms nothing.
func orgOutsiderExpectation(Row) Expectation {
	return Deny404
}

// isWrite reports whether the method mutates, which is what a read-only
// token's scopes refuse.
func isWrite(method string) bool {
	return method != http.MethodGet && method != http.MethodHead
}

// namesProjectThroughOrg is a route under an org that reads one of its
// projects: a token bound to another project finds no such project there.
func namesProjectThroughOrg(row Row) bool {
	return row.Param == ParamOrg && strings.Contains(row.Pattern, "{"+ParamProject+"}")
}
