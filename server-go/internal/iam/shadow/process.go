package shadow

import (
	"context"
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// process finds the row the request reached, decides it and compares.
func (s *Shadow) process(ctx context.Context, queued job) {
	match, found := routepolicy.LookupMatch(queued.method, queued.path)
	if !found {
		s.reportPath(Result{RealStatus: queued.status}, nil, queued)
		s.emit(Result{Kind: KindNoRow, RealStatus: queued.status})
		return
	}
	base := Result{Method: queued.method, Route: match.Row.Pattern, Action: string(match.Row.Action), RealStatus: queued.status}
	s.reportReading(base, match, queued)
	s.reportPath(base, &match.Row, queued)
	if kind, below := authenticatesBelow[match.Row.Auth]; below {
		s.emit(withKind(base, kind))
		return
	}
	s.decide(ctx, base, match, queued)
}

// authenticatesBelow are the routes whose handler reads the credential itself (a function JWT, the
// runtime token, the forwarder's, the waker's or a registry pull credential), so the credential on the context is
// nobody's and the decision would call every call anonymous. They are counted by family, never judged.
var authenticatesBelow = map[routepolicy.AuthClass]Kind{
	routepolicy.AuthFunctionJWT:    KindSkippedFunctionJWT,
	routepolicy.AuthRuntimeToken:   KindSkippedRuntimeToken,
	routepolicy.AuthForwarderToken: KindSkippedInternalToken,
	routepolicy.AuthRegistryPull:   KindSkippedInternalToken,
	routepolicy.AuthWakerToken:     KindSkippedInternalToken,
}

// reportReading counts where the table's reading of the request and the
// router's differ: the route and its parameters.
func (s *Shadow) reportReading(base Result, match routepolicy.Match, queued job) {
	switch {
	case answeredBeforeRouting(queued):
		s.emit(withKind(base, KindUnrouted))
	case !Agrees(match.Row.Pattern, queued.routedPattern):
		base.Routed = queued.routedPattern
		s.emit(withKind(base, KindPatternMismatch))
	case SamePattern(match.Row.Pattern, queued.routedPattern) && queued.rawPath == "" && !sameParams(match.Params, queued.routedParams):
		s.emit(withKind(base, KindParamsMismatch))
	}
}

// answeredBeforeRouting is a request a gate above the router refused (the metrics-key
// and capability gates), so the router reports no route at all. The router's own
// 404 and 405 also report none, and those, for a path the table has a row for, are
// the table and the router disagreeing.
func answeredBeforeRouting(queued job) bool {
	return queued.routedPattern == "" && queued.status != http.StatusNotFound && queued.status != http.StatusMethodNotAllowed
}

// reportPath counts a path that is not plain: an escaped one outside the tail of
// a wildcard row, or one with a dot segment. A request that matched no row is
// counted too, since those are the paths a refusal would be for.
func (s *Shadow) reportPath(base Result, row *routepolicy.Row, queued job) {
	switch decision.CheckPath(queued.path, queued.rawPath, row) {
	case decision.PathEncoded:
		s.emit(withKind(base, KindPathEncoded))
	case decision.PathDotSegment:
		s.emit(withKind(base, KindPathDotSegment))
	}
}

func (s *Shadow) decide(ctx context.Context, base Result, match routepolicy.Match, queued job) {
	caller := queued.credential.CallerFor(match.Row)
	resource := decision.Resolve(ctx, s.directory, match, queued.bodyOrg)
	caller, err := s.withBoundContainer(ctx, caller, match.Row, resource)
	if err != nil {
		s.emit(withKind(base, KindSkippedUnavailable))
		return
	}
	grants, err := s.grantsFor(ctx, caller, resource)
	if err != nil || ctx.Err() != nil {
		s.emit(withKind(base, unansweredKind(ctx, err)))
		return
	}
	keyGrants, err := s.keyGrantsFor(ctx, queued.credential, caller, resource)
	if err != nil || ctx.Err() != nil {
		s.emit(withKind(base, unansweredKind(ctx, err)))
		return
	}
	answer := decision.Decide(decision.Input{
		Row: match.Row, Method: queued.method, Caller: caller, Resource: resource, Grants: grants, GrantsOrgID: resource.OrgID,
		KeyGrants: keyGrants,
	})
	if namesNoOrg(match.Row, queued) && answer.Reason == decision.ReasonUnresolved {
		s.emit(withKind(base, KindSkippedBodyOrg))
		return
	}
	kind, direction := classify(answer, queued.status)
	if changedItsOwnState(match, queued.method, queued.status, caller, answer, direction) {
		kind, direction = KindSkippedStateChanged, ""
	}
	if ctx.Err() != nil {
		kind = KindTimeout
	}
	base.Kind, base.Direction, base.Decision, base.Reason = kind, direction, answer.Status, string(answer.Reason)
	s.emit(base)
}

// namesNoOrg is a request whose org is in the body and that no handler reported one for: a gate refused it
// first, or the handler never got as far as the org. What the decision says before it needs the org is
// still compared; once it needs one it has none, and the request is counted as skipped.
func namesNoOrg(row routepolicy.Row, queued job) bool {
	return row.BodyOrgRole != "" && queued.bodyOrg == ""
}

// grantsFor reads the caller's attachments in the org that owns the resource,
// when there is a person and an org to read them for.
func (s *Shadow) grantsFor(ctx context.Context, caller decision.Caller, resource decision.Resource) ([]iam.Grant, error) {
	if caller.Anonymous || caller.UserID == "" || len(caller.Capabilities) > 0 || resource.OrgID == "" {
		return nil, nil
	}
	return iam.LoadGrants(ctx, s.grants, s.cache, resource.OrgID, caller.UserID)
}

// keyGrantsFor reads the policy of a key that carries one, for a resource of the key's own org.
func (s *Shadow) keyGrantsFor(ctx context.Context, credential Credential, caller decision.Caller, resource decision.Resource) ([]iam.Grant, error) {
	if caller.KeyPolicyOrgID == "" || caller.KeyPolicyOrgID != resource.OrgID {
		return nil, nil
	}
	source, ok := s.grants.(iam.KeyPolicySource)
	if !ok {
		return nil, errNoKeyPolicySource
	}
	return iam.LoadKeyPolicy(ctx, source, s.cache, caller.KeyPolicyOrgID, credential.token.PolicyRef)
}

var errNoKeyPolicySource = errors.New("the store cannot read key policies")

func unansweredKind(ctx context.Context, err error) Kind {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return KindTimeout
	}
	return KindSkippedGrants
}

func withKind(result Result, kind Kind) Result {
	result.Kind = kind
	return result
}
