// Package enforce lets the policy decision answer a request before its handler runs (EXC-979, EXC-444
// phase 7). The gate is mounted once, on the root router, behind every credential gate, and does
// nothing while FEATURE_IAM is off. While it is on, every request is looked up in the route table and
// decided by the same decision.Decide the shadow check proved; a request is refused when the decision
// refuses it, when no row matches it, when its path is not one the router and the table read the same
// way, or when anything the decision needs cannot be read. A refusal is never an allow, and a store
// that is down is a 503.
//
// The gates below the gate (project access, the role rungs, the platform permissions) stay mounted
// and keep their bodies. A request must pass both, so the answer is never wider than either. The
// gate only ever adds a refusal.
package enforce

import (
	"context"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

const (
	policyCacheEntries = 512
	// defaultTimeout bounds every database read one decision makes.
	defaultTimeout = 3 * time.Second

	// The reasons only this gate gives; the others are the decision's.
	reasonNoRow       decision.Reason = "no-route-row"
	reasonOwnGate     decision.Reason = "service-account-gate"
	reasonUnsafePath  decision.Reason = "unsafe-path"
	reasonNotWired    decision.Reason = "store-cannot-decide"
	reasonInternalErr decision.Reason = "internal-error"
)

// Verdict is what the gate did with one request while the flag was on.
type Verdict string

const (
	// Allowed: the decision allowed it, and the gates below still run.
	Allowed Verdict = "allowed"
	// Refused: the gate answered the request itself; no handler ran.
	Refused Verdict = "refused"
	// Deferred: the decision is not this gate's to make before the handler (a platform service token,
	// a preflight, a route whose org is in the body); the gates and the handler below decide it.
	Deferred Verdict = "deferred"
)

// Outcome is one verdict with the words that explain it. It carries no path, id, token or body.
type Outcome struct {
	Verdict Verdict
	Status  int
	Reason  decision.Reason
	Method  string
	Route   string
}

// Options wires one Gate. Flags, Directory and Grants are required; a gate without the last two
// refuses every request while the flag is on.
type Options struct {
	Flags     features.Flags
	Directory decision.Directory
	Grants    iam.GrantSource
	Timeout   time.Duration
	// Observe is told each Outcome after the request is judged; tests read it.
	Observe func(Outcome)
}

// Gate is the middleware that lets the policy decision answer a request before its handler runs.
type Gate struct {
	flags     features.Flags
	directory decision.Directory
	grants    iam.GrantSource
	keys      iam.KeyPolicySource
	cache     *iam.Cache
	timeout   time.Duration
	observe   func(Outcome)
}

// New builds a Gate.
func New(options Options) *Gate {
	gate := &Gate{
		flags: options.Flags, directory: options.Directory, grants: options.Grants,
		cache: iam.NewCache(policyCacheEntries), timeout: options.Timeout, observe: options.Observe,
	}
	gate.keys, _ = options.Grants.(iam.KeyPolicySource)
	if gate.timeout <= 0 {
		gate.timeout = defaultTimeout
	}
	return gate
}

// Middleware answers the request exactly as next does while the flag is off. With it on, the request
// goes to next only when it is allowed, or is left to the gates below (Deferred); it carries the policies'
// checker, and when it was allowed, the mark that says so, which is what the role rungs below pass on.
func (g *Gate) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !features.Enabled(r.Context(), g.flags, features.IAMEnforce) {
			if keyPolicyOf(r.Context()).applies() {
				// Only the policies can honour a key's own policy; the roles below would give it its owner's all.
				refuse(w, http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		reads := newRequestReads(g, keyPolicyOf(r.Context()))
		outcome := g.judge(r, reads)
		g.report(outcome)
		if outcome.Verdict == Refused {
			refuse(w, outcome.Status)
			return
		}
		ctx := policyctx.With(r.Context(), reads)
		if outcome.Verdict == Allowed {
			ctx = policyctx.MarkDecided(ctx)
		} else {
			ctx = policyctx.MarkUndecided(ctx)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// judge decides one request. A panic is a refusal.
func (g *Gate) judge(r *http.Request, reads *requestReads) (outcome Outcome) {
	outcome.Method = r.Method
	defer func() {
		if recover() != nil {
			outcome = Outcome{Verdict: Refused, Status: http.StatusServiceUnavailable, Reason: reasonInternalErr, Method: r.Method}
		}
	}()
	if g.directory == nil || g.grants == nil {
		return refusal(r, "", http.StatusServiceUnavailable, reasonNotWired)
	}
	if r.Method == http.MethodOptions {
		return deferral(r, "", decision.ReasonPreflight)
	}
	match, found := routepolicy.LookupMatch(r.Method, r.URL.Path)
	if !found {
		return refusal(r, "", http.StatusForbidden, reasonNoRow)
	}
	if decision.CheckPath(r.URL.Path, r.URL.RawPath, &match.Row) != decision.PathClean {
		return refusal(r, match.Row.Pattern, http.StatusForbidden, reasonUnsafePath)
	}
	if _, isAccount := auth.GetServiceAccountPrincipal(r.Context()); isAccount {
		return judgeAccount(r, match)
	}
	if authenticatesBelow(match.Row) {
		return deferral(r, match.Row.Pattern, decision.ReasonCredentialNotHeld)
	}
	if match.Row.BodyOrgRole != "" {
		return deferral(r, match.Row.Pattern, decision.ReasonHandlerChecks)
	}
	ctx, cancel := context.WithTimeout(r.Context(), g.timeout)
	defer cancel()
	return outcomeOf(r, match, g.decide(ctx, r, match, reads))
}

// decide is the shadow check's own steps: resolve the resource from the database, read the caller's
// attachments in its org, decide. A failed read is a refusal.
func (g *Gate) decide(ctx context.Context, r *http.Request, match routepolicy.Match, reads *requestReads) decision.Decision {
	caller := shadow.CredentialOf(ctx).CallerFor(match.Row)
	input := decision.Input{Row: match.Row, Method: r.Method, Caller: caller}
	// Nothing about the resource changes the answer for these, so no read.
	if match.Row.Auth == routepolicy.AuthPublic || len(caller.Capabilities) > 0 || caller.Anonymous {
		return decision.Decide(input)
	}
	resource := decision.Resolve(ctx, g.directory, match, "")
	if resource.Unavailable || ctx.Err() != nil {
		return unavailableDecision(decision.ReasonLookupUnavailable)
	}
	caller, err := decision.BindContainer(ctx, g.directory, caller, match.Row, resource)
	if err != nil || ctx.Err() != nil {
		return unavailableDecision(decision.ReasonLookupUnavailable)
	}
	input.Caller, input.Resource, input.GrantsOrgID = caller, resource, resource.OrgID
	if caller.Anonymous || caller.UserID == "" || resource.OrgID == "" {
		return decision.Decide(input)
	}
	grants, err := reads.load(ctx, resource.OrgID, caller.UserID)
	if err != nil || ctx.Err() != nil {
		return unavailableDecision(decision.ReasonGrantsUnavailable)
	}
	input.Grants = grants
	if input.KeyGrants, err = reads.loadKey(ctx, resource.OrgID); err != nil || ctx.Err() != nil {
		return unavailableDecision(decision.ReasonGrantsUnavailable)
	}
	return decision.Decide(input)
}

func unavailableDecision(reason decision.Reason) decision.Decision {
	return decision.Decision{Status: http.StatusServiceUnavailable, Reason: reason}
}

// authenticatesBelow is a route whose handler reads its own credential (a function JWT, the runtime
// token, the forwarder's, the waker's or a registry pull credential): the credential on the context is nobody's,
// so no decision about a person can be made for it here, and none of them is a Studio identity.
func authenticatesBelow(row routepolicy.Row) bool {
	switch row.Auth {
	case routepolicy.AuthFunctionJWT, routepolicy.AuthRuntimeToken, routepolicy.AuthForwarderToken, routepolicy.AuthRegistryPull,
		routepolicy.AuthWakerToken:
		return true
	}
	return false
}

func outcomeOf(r *http.Request, match routepolicy.Match, answer decision.Decision) Outcome {
	switch {
	case answer.OutOfScope:
		return deferral(r, match.Row.Pattern, answer.Reason)
	case answer.Allowed:
		return Outcome{Verdict: Allowed, Reason: answer.Reason, Method: r.Method, Route: match.Row.Pattern}
	}
	return refusal(r, match.Row.Pattern, refusalStatus(answer.Status), answer.Reason)
}

// refusalStatus keeps a refusal a refusal: a decision that refused with no status is a 403.
func refusalStatus(status int) int {
	if status < http.StatusBadRequest {
		return http.StatusForbidden
	}
	return status
}

func refusal(r *http.Request, route string, status int, reason decision.Reason) Outcome {
	return Outcome{Verdict: Refused, Status: status, Reason: reason, Method: r.Method, Route: route}
}

func deferral(r *http.Request, route string, reason decision.Reason) Outcome {
	return Outcome{Verdict: Deferred, Reason: reason, Method: r.Method, Route: route}
}

func (g *Gate) report(outcome Outcome) {
	count(outcome)
	if g.observe != nil {
		g.observe(outcome)
	}
}

// judgeAccount passes a service account only with the permit ServiceAccountGate gave this request, after
// deciding it from the account's own policies, for this route's action.
func judgeAccount(r *http.Request, match routepolicy.Match) Outcome {
	permit, held := auth.ServiceAccountPermitOf(r.Context())
	if !held || permit.Action != string(match.Row.Action) {
		return refusal(r, match.Row.Pattern, http.StatusForbidden, reasonOwnGate)
	}
	return deferral(r, match.Row.Pattern, reasonOwnGate)
}
