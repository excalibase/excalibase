package decision

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// decideTenant is the last two steps: is the caller in the org that owns the
// resource (an outsider meets 404, so the id confirms nothing), and do the
// policies attached to them allow the action on it (403).
func decideTenant(in Input) Decision {
	row := in.Row
	if row.Param == routepolicy.ParamNone && row.BodyOrgRole == "" {
		return allow(in, ReasonNoTenant)
	}
	if refused, found := refuseUnusableResource(in); found {
		return refused
	}
	if in.Caller.hasKeyPolicy() && in.Caller.KeyPolicyOrgID != in.Resource.OrgID {
		return deny(in, outsiderStatus(row), ReasonOutsideKeyOrg)
	}
	if !isMember(in.Grants, in.Resource) {
		return deny(in, outsiderStatus(row), ReasonNotAMember)
	}
	if readOnlySecret(in) {
		return deny(in, policyRefusalStatus(in), ReasonSecretForReadOnly)
	}
	if row.Action == "" {
		return deny(in, policyRefusalStatus(in), ReasonNoAction)
	}
	// Leaving is each member's own to do; a key with a policy of its own does not leave for its maker.
	if in.OnOneself && !in.Caller.hasKeyPolicy() {
		return allow(in, ReasonOneself)
	}
	return decideByPolicy(in)
}

// outsiderStatus is what a caller outside the org, or naming one that is not there, is told: 404, so an
// id confirms nothing. A route whose org is in the body is answered by its handler with 403 whoever asks
// and whatever the org, which confirms nothing either, and the answer does not move.
func outsiderStatus(row routepolicy.Row) int {
	if row.Param == routepolicy.ParamNone && row.BodyOrgRole != "" {
		return http.StatusForbidden
	}
	return http.StatusNotFound
}

// refuseUnusableResource refuses what did not resolve, or resolved for another
// org than the one the grants were read for.
func refuseUnusableResource(in Input) (Decision, bool) {
	resource := in.Resource
	switch {
	case resource.Unavailable:
		return deny(in, http.StatusServiceUnavailable, ReasonLookupUnavailable), true
	case !resource.resolved() || resource.Kind == KindNone:
		return deny(in, outsiderStatus(in.Row), ReasonUnresolved), true
	case in.GrantsOrgID != resource.OrgID:
		return deny(in, http.StatusForbidden, ReasonGrantsOfAnotherOrg), true
	}
	return Decision{}, false
}

// isMember is whether any attachment of the caller reaches the resource's org
// and, for something inside a project, that project. A member of an org with
// nothing org-wide sees another project as an outsider would.
func isMember(grants []iam.Grant, resource Resource) bool {
	for _, grant := range grants {
		if resource.Kind == KindOrg || grant.Scope == iam.ScopeAll || grant.Scope == iam.ProjectScope(resource.ProjectID) {
			return true
		}
	}
	return false
}

func decideByPolicy(in Input) Decision {
	verdict := decideBoth(in, in.Row.Action, in.Resource.Name)
	if verdict.Allowed {
		allowed := allow(in, ReasonAllowed)
		allowed.Policy = verdict
		return allowed
	}
	refused := deny(in, policyRefusalStatus(in), policyReason(verdict.Outcome))
	refused.Policy = verdict
	return refused
}

// policyRefusalStatus is 403, except for a project the policies do not let the caller see: that is told what
// an id that is not there is told, so a refusal never confirms the project exists. The org's own routes
// keep the 403, since a caller who is in the org is not hidden from it.
func policyRefusalStatus(in Input) int {
	if in.Resource.Kind == KindProject && !decideBoth(in, authz.ProjectGet, "project/"+in.Resource.ProjectID).Allowed {
		return http.StatusNotFound
	}
	return http.StatusForbidden
}

func policyReason(outcome iam.Outcome) Reason {
	switch outcome {
	case iam.OutcomeExplicitDeny:
		return ReasonExplicitDeny
	case iam.OutcomeNoAllow:
		return ReasonNoAllow
	}
	return ReasonInvalidPolicyInput
}

// decideBoth is what the caller's grants say, narrowed by the policy of a key that carries one: the action is allowed
// only when both allow it, and a refusal names the one that refused.
func decideBoth(in Input, action authz.Action, resource string) iam.Decision {
	verdict := iam.Decide(in.Grants, action, resource)
	if !verdict.Allowed || !in.Caller.hasKeyPolicy() {
		return verdict
	}
	return iam.Decide(in.KeyGrants, action, resource)
}
