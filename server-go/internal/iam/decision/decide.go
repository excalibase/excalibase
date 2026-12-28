package decision

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// Reason says why a request was allowed or refused, for the audit log. It is a
// fixed word, never text from the request.
type Reason string

const (
	ReasonAllowed            Reason = "allowed"
	ReasonPublicRoute        Reason = "public-route"
	ReasonNoTenant           Reason = "no-tenant"
	ReasonHandlerChecks      Reason = "handler-checks"
	ReasonPlatformPermission Reason = "platform-permission"
	ReasonNoPlatformPerm     Reason = "no-platform-permission"
	ReasonNotAuthenticated   Reason = "not-authenticated"
	ReasonCredentialNotHeld  Reason = "credential-not-held"
	ReasonInternalOnly       Reason = "internal-listener-only"
	ReasonUnknownAuthClass   Reason = "unknown-auth-class"
	ReasonCredentialMark     Reason = "credential-mark"
	ReasonServiceOnly        Reason = "service-only"
	ReasonOutsideBinding     Reason = "outside-token-binding"
	ReasonHidden             Reason = "hidden-route"
	ReasonTokenLimit         Reason = "token-limit"
	ReasonSessionOnly        Reason = "session-only"
	ReasonSecretForReadOnly  Reason = "secret-for-read-only"
	ReasonCapability         Reason = "capability-token"
	ReasonCapabilityGate     Reason = "capability-gate"
	ReasonPreflight          Reason = "preflight"
	ReasonUnresolved         Reason = "unresolved-resource"
	ReasonLookupUnavailable  Reason = "lookup-unavailable"
	ReasonNotAMember         Reason = "not-a-member"
	ReasonNoAction           Reason = "no-action"
	ReasonGrantsOfAnotherOrg Reason = "grants-of-another-org"
	ReasonExplicitDeny       Reason = "explicit-deny"
	ReasonNoAllow            Reason = "no-allow"
	ReasonInvalidPolicyInput Reason = "invalid-policy-input"
	ReasonPlatformOutsider   Reason = "platform-admin-is-not-a-member"
	ReasonOutsideKeyOrg      Reason = "outside-key-policy-org"
	ReasonOneself            Reason = "on-oneself"
)

// Input is everything one decision needs. The row is the matched route; the
// resource is the one Resolve found for it, in the org that owns it; the
// grants are the caller's attachments in that same org.
type Input struct {
	Row      routepolicy.Row
	Method   string
	Caller   Caller
	Resource Resource
	Grants   []iam.Grant
	// GrantsOrgID is the org the grants were read for. A decision on a
	// resource of any other org is refused.
	GrantsOrgID string
	// KeyGrants is the policy of an access key that carries one (Caller.KeyPolicyOrgID). An action is allowed only
	// when the grants and the key's policy both allow it; a key whose policy was not read is allowed nothing.
	KeyGrants []iam.Grant
	// OnOneself is that the request names the caller where the row lets a member act on themself (Row.OwnParam).
	OnOneself bool
}

// Decision is the answer. Status is the response a refusal would carry and is
// 0 for an allow. OutOfScope marks a request this function does not answer: a
// platform capability token is judged by the capability gate, and a preflight
// never reaches a route. An out-of-scope decision is never an allow.
type Decision struct {
	Allowed    bool
	OutOfScope bool
	Status     int
	Reason     Reason
	Action     authz.Action
	Resource   string
	// Target is the resolved resource the name above is made of.
	Target Resource
	// Policy is what the policies said, when they decided.
	Policy iam.Decision
}

func allow(in Input, reason Reason) Decision {
	return Decision{Allowed: true, Reason: reason, Action: in.Row.Action, Resource: in.Resource.Name, Target: in.Resource, Policy: iam.Decision{Statement: -1}}
}

func deny(in Input, status int, reason Reason) Decision {
	return Decision{Status: status, Reason: reason, Action: in.Row.Action, Resource: in.Resource.Name, Target: in.Resource, Policy: iam.Decision{Statement: -1}}
}

func outOfScope(in Input, reason Reason) Decision {
	refused := deny(in, http.StatusForbidden, reason)
	refused.OutOfScope = true
	return refused
}

// Decide answers whether the caller may make the request. The order is the
// route table's: the credential's class, its own limits, the platform
// permission, whether the caller is a member (an outsider is 404), and last
// the policies (403). Every path that is not an explicit allow is a deny.
func Decide(in Input) Decision {
	if in.Method == http.MethodOptions {
		return outOfScope(in, ReasonPreflight)
	}
	if in.Caller.isCapabilityToken() {
		return decideCapability(in)
	}
	if in.Caller.SiteDeployToken && !in.Row.SiteDeployToken || in.Caller.MetricsKey && !in.Row.MetricsKey {
		return deny(in, http.StatusForbidden, ReasonCredentialMark)
	}
	switch in.Row.Auth {
	case routepolicy.AuthPublic:
		return allow(in, ReasonPublicRoute)
	case routepolicy.AuthFunctionJWT, routepolicy.AuthRuntimeToken:
		return deny(in, http.StatusUnauthorized, ReasonCredentialNotHeld)
	case routepolicy.AuthForwarderToken, routepolicy.AuthRegistryPull, routepolicy.AuthWakerToken:
		return deny(in, http.StatusNotFound, ReasonInternalOnly)
	case routepolicy.AuthSession, routepolicy.AuthHandlerSession:
		return decideSession(in)
	}
	return deny(in, http.StatusForbidden, ReasonUnknownAuthClass)
}

func decideCapability(in Input) Decision {
	switch {
	case in.Row.Bootstrap && in.Caller.holdsBootstrapCapability(), in.Caller.mayUnseal(in):
		return allow(in, ReasonCapability)
	case in.Row.Bootstrap || in.Row.Capability == "":
		return deny(in, http.StatusForbidden, ReasonCapability)
	}
	return outOfScope(in, ReasonCapabilityGate)
}

func isWrite(method string) bool { return method != http.MethodGet && method != http.MethodHead }

// decideSession applies the gates a session or a personal token meets.
func decideSession(in Input) Decision {
	row, caller := in.Row, in.Caller
	switch {
	case caller.Anonymous:
		return deny(in, http.StatusUnauthorized, ReasonNotAuthenticated)
	case row.Auth == routepolicy.AuthHandlerSession:
		return allow(in, ReasonHandlerChecks)
	case row.ServiceOnly:
		return deny(in, http.StatusForbidden, ReasonServiceOnly)
	case row.Param == routepolicy.ParamProject && outsideBinding(in):
		return deny(in, http.StatusNotFound, ReasonOutsideBinding)
	case row.Param == routepolicy.ParamProject && markNotBoundHere(in):
		return deny(in, http.StatusForbidden, ReasonOutsideBinding)
	case row.HiddenFromOthers:
		return decideHidden(in)
	case tokenRefused(in):
		return deny(in, http.StatusForbidden, ReasonTokenLimit)
	case row.SessionOnly && (caller.NonSession || caller.Restricted):
		return deny(in, http.StatusForbidden, ReasonSessionOnly)
	case namesProjectThroughOrg(in) && outsideContainerBinding(in):
		return deny(in, http.StatusNotFound, ReasonOutsideBinding)
	case isPlatformOutsider(in):
		return deny(in, http.StatusNotFound, ReasonPlatformOutsider)
	case refusesSecretBeforeMembership(in):
		return deny(in, http.StatusForbidden, ReasonSecretForReadOnly)
	case row.Permission != "":
		return decidePlatform(in)
	}
	return decideTenant(in)
}

// refusesSecretBeforeMembership is a read-only credential on a route that discloses a secret, where
// no tenant is looked up first. On a tenant route the caller meets membership first (an outsider is
// told 404, as the live gates do) and decideTenant refuses the secret after it.
func refusesSecretBeforeMembership(in Input) bool {
	return readOnlySecret(in) && (in.Row.Permission != "" || !namesTenant(in.Row))
}

func readOnlySecret(in Input) bool {
	return in.Row.Discloses == routepolicy.Secret && in.Caller.ReadOnly
}

func namesTenant(row routepolicy.Row) bool {
	return row.Param == routepolicy.ParamProject || row.Param == routepolicy.ParamOrg || row.BodyOrgRole != ""
}

func decidePlatform(in Input) Decision {
	if in.Caller.PlatformAdmin {
		return allow(in, ReasonPlatformPermission)
	}
	return deny(in, http.StatusForbidden, ReasonNoPlatformPerm)
}

// decideHidden: a staff-only route is not even confirmed to exist to anyone
// but a platform admin's own, unnarrowed session.
func decideHidden(in Input) Decision {
	caller := in.Caller
	switch {
	case isWrite(in.Method) && caller.ReadOnly:
		return deny(in, http.StatusForbidden, ReasonTokenLimit)
	// A hidden project route gives platform authority no reach into a customer's project.
	case isPlatformOutsider(in):
		return deny(in, http.StatusNotFound, ReasonPlatformOutsider)
	case caller.PlatformAdmin && !caller.ReadOnly && !caller.Restricted && !caller.NonSession:
		return allow(in, ReasonPlatformPermission)
	}
	return deny(in, http.StatusNotFound, ReasonHidden)
}

func outsideBinding(in Input) bool {
	return in.Caller.BoundProjectID != "" && in.Caller.BoundProjectID != in.Resource.PathID
}

// namesProjectThroughOrg is a route under an org that reads one of its projects
// (its members): the project is in the path but the route is the org's.
func namesProjectThroughOrg(in Input) bool {
	return in.Row.Param == routepolicy.ParamOrg && in.Resource.Kind == KindProject
}

func outsideContainerBinding(in Input) bool {
	return in.Caller.BoundProjectID != "" && in.Caller.BoundContainerID != in.Resource.ProjectID
}

// markNotBoundHere is a deploy token or metrics key that is not tied to the
// project, and for a deploy token the site, the route names. Both are minted
// for one target, so a token that names none is refused, not trusted.
func markNotBoundHere(in Input) bool {
	caller := in.Caller
	if caller.SiteDeployToken && (caller.BoundSiteID == "" || caller.BoundSiteID != in.Resource.SiteID) {
		return true
	}
	return (caller.SiteDeployToken || caller.MetricsKey) && caller.BoundProjectID == ""
}

func tokenRefused(in Input) bool {
	caller, row := in.Caller, in.Row
	return isWrite(in.Method) && caller.ReadOnly || row.Unrestricted && caller.Restricted || row.Unbound && caller.BoundProjectID != ""
}

// isPlatformOutsider: platform authority does not reach a customer's project
// or org. A platform admin meets the membership rule like anyone, and only a
// route that names a platform permission is theirs (EXC-757).
func isPlatformOutsider(in Input) bool {
	tenantRoute := in.Row.Param == routepolicy.ParamProject || in.Row.Param == routepolicy.ParamOrg
	return in.Caller.PlatformAdmin && tenantRoute && in.Row.Permission == "" && len(in.Grants) == 0
}
