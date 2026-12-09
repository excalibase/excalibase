package shadow

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// Kind says what became of one request: compared, or why it was not.
type Kind string

const (
	KindCompared           Kind = "compared"
	KindSkippedStatus      Kind = "skipped_status"
	KindSkippedUnavailable Kind = "skipped_lookup_unavailable"
	KindSkippedOutOfScope  Kind = "skipped_out_of_scope"
	// KindSkippedBodyOrg is a request that names its org in the body and that no handler reported one for,
	// where the decision needs the org to answer.
	KindSkippedBodyOrg Kind = "skipped_body_org"
	KindSkippedGrants  Kind = "skipped_grants"
	// KindSkippedStateChanged is a write that succeeded and may itself have
	// changed what the decision reads, so a refusal is not compared.
	KindSkippedStateChanged Kind = "skipped_state_changed"
	// KindSkippedPoolBusy is a check not started because the platform pool was busy.
	KindSkippedPoolBusy Kind = "skipped_pool_busy"
	// The route authenticates below the shadow, with a credential this check never sees.
	KindSkippedFunctionJWT   Kind = "skipped_function_jwt"
	KindSkippedRuntimeToken  Kind = "skipped_runtime_token"
	KindSkippedInternalToken Kind = "skipped_internal_token"
	KindNoRow                Kind = "no_row"
	KindUnrouted             Kind = "unrouted"
	KindTimeout              Kind = "timeout"
	KindPanic                Kind = "panic"
	KindDropped              Kind = "dropped"
	KindPatternMismatch      Kind = "pattern_mismatch"
	KindParamsMismatch       Kind = "params_mismatch"
	KindPathEncoded          Kind = "path_encoded"
	KindPathDotSegment       Kind = "path_dot_segment"
)

// Direction is how the decision and the real answer line up.
type Direction string

const (
	DirectionBothAllow       Direction = "both_allow"
	DirectionBothRefuse      Direction = "both_refuse"
	DirectionDecisionAllows  Direction = "decision_allows_real_refuses"
	DirectionDecisionRefuses Direction = "decision_refuses_real_allows"
	DirectionStatusDiffers   Direction = "status_differs"
)

// Mismatch is whether the direction is a disagreement.
func (d Direction) Mismatch() bool {
	return d != DirectionBothAllow && d != DirectionBothRefuse
}

// realRefusal is whether a status is the answer of a gate that refused. Any
// other status means the request got past every gate and a handler answered.
func realRefusal(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound
}

// notAnAuthorisationAnswer is a status that says nothing about who may call:
// the rate limiter, the body limit, a timeout, a server error.
func notAnAuthorisationAnswer(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusRequestEntityTooLarge ||
		status == http.StatusRequestTimeout || status >= http.StatusInternalServerError
}

// classify compares what the policies say with the status the request got. A
// hijacked connection writes no status and means a handler took it, so it
// counts as served.
func classify(answer decision.Decision, status int) (Kind, Direction) {
	switch {
	case answer.OutOfScope:
		return KindSkippedOutOfScope, ""
	case answer.Reason == decision.ReasonLookupUnavailable:
		return KindSkippedUnavailable, ""
	case notAnAuthorisationAnswer(status):
		return KindSkippedStatus, ""
	}
	return KindCompared, directionOf(answer, realRefusal(status), status)
}

// changedItsOwnState is whether the decision's refusal of a succeeded write is explained by the write
// itself, for a signed-in caller: a delete of the org, project or database removed what the decision
// resolves, or a change to the caller's own membership took away what the decision then looks for.
// Anything else, an anonymous caller, a token's limits, an explicit deny, stays a mismatch.
func changedItsOwnState(match routepolicy.Match, method string, status int, caller decision.Caller, answer decision.Decision, direction Direction) bool {
	succeededWrite := method != http.MethodGet && method != http.MethodHead && status >= http.StatusOK && status < http.StatusMultipleChoices
	if direction != DirectionDecisionRefuses || !succeededWrite || caller.Anonymous || caller.UserID == "" {
		return false
	}
	switch match.Row.Action {
	case authz.OrgDelete, authz.ProjectDelete, authz.DatabaseDelete:
		return method == http.MethodDelete && answer.Reason == decision.ReasonUnresolved
	case authz.IAMUpdateMember, authz.IAMRemoveMember, authz.IAMManageProjectMembers:
		return method != http.MethodPost && match.Params[memberParam] == caller.UserID && lostMembership(answer.Reason)
	}
	return false
}

// memberParam is the path parameter that names the member a request changes.
const memberParam = "userId"

func lostMembership(reason decision.Reason) bool {
	return reason == decision.ReasonNotAMember || reason == decision.ReasonNoAllow
}

func directionOf(answer decision.Decision, refused bool, status int) Direction {
	switch {
	case answer.Allowed && !refused:
		return DirectionBothAllow
	case answer.Allowed:
		return DirectionDecisionAllows
	case !refused:
		return DirectionDecisionRefuses
	case answer.Status == status:
		return DirectionBothRefuse
	}
	return DirectionStatusDiffers
}
