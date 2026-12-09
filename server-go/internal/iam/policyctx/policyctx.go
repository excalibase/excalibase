// Package policyctx carries, on a request's context, what the policies attached to a person say, for the
// gates and checks that run after the enforcing gate has judged the request (EXC-979). The gate puts a
// Checker on the context while FEATURE_IAMENFORCE is on; a context without one is a request the policies
// have no say in, and every role answer stays what it is today. With one, a role never decides: a check asks
// the person's Standing, and a Standing that could not be read answers no, never yes.
package policyctx

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// ErrUnreadable is a policy answer that could not be read: the store was down or slow. It is never a "no":
// a gate answers 503 on it, and a caller that would act for good on a refusal must stop and retry instead.
var ErrUnreadable = errors.New("the policies could not be read")

// RoleCustom is what Standing.Role says for a person whose access comes from no managed role policy.
const RoleCustom = "custom"

// Standing is what the policies of one person say about one org or one project of it. It is read once, on
// first use, and holds for the request.
type Standing interface {
	// Member is whether the person has an attachment that reaches the resource's org and, for a project,
	// that project. Someone who is not is told the resource does not exist. An error is ErrUnreadable.
	Member() (bool, error)
	// May is whether the policies allow the person the action on the resource. A person who is not a member,
	// a resource that did not resolve and a read that failed all answer no.
	May(action authz.Action) bool
	// Role is the org role the person's managed policy reproduces, or RoleCustom: for display only, never
	// for a decision.
	Role() string
}

// Checker reads the standing of a person.
type Checker interface {
	// ForProject is the person's standing on the project the id names, in either spelling of a database id
	// or a container's.
	ForProject(ctx context.Context, userID, projectID string) Standing
	// ForOrg is the person's standing on the org itself.
	ForOrg(ctx context.Context, userID, orgID string) Standing
}

type checkerKey struct{}

type decidedKey struct{}

// With returns ctx carrying the checker.
func With(ctx context.Context, checker Checker) context.Context {
	return context.WithValue(ctx, checkerKey{}, checker)
}

// From is the checker on ctx, or nil when the policies have no say in the request.
func From(ctx context.Context) Checker {
	checker, _ := ctx.Value(checkerKey{}).(Checker)
	return checker
}

// Enforcing is whether the policies decide the request, so that no role may.
func Enforcing(ctx context.Context) bool { return From(ctx) != nil }

// MarkDecided records that the gate judged this request against its route's action and allowed it.
func MarkDecided(ctx context.Context) context.Context {
	return context.WithValue(ctx, decidedKey{}, true)
}

// MarkUndecided records that the gate did not allow this request, whatever the context it was built from said:
// a request made inside an allowed one (an MCP tool call) never inherits the outer decision.
func MarkUndecided(ctx context.Context) context.Context {
	return context.WithValue(ctx, decidedKey{}, false)
}

// Decided is whether the gate allowed this request on the policies. A role gate that has stepped aside
// for the policies passes a request only when it is.
func Decided(ctx context.Context) bool {
	decided, _ := ctx.Value(decidedKey{}).(bool)
	return decided
}

// ProjectStanding is the person's standing on the project while the policies decide, nil when they do not.
func ProjectStanding(ctx context.Context, userID, projectID string) Standing {
	if checker := From(ctx); checker != nil {
		return checker.ForProject(ctx, userID, projectID)
	}
	return nil
}

// OrgStanding is the person's standing on the org while the policies decide, nil when they do not.
func OrgStanding(ctx context.Context, userID, orgID string) Standing {
	if checker := From(ctx); checker != nil {
		return checker.ForOrg(ctx, userID, orgID)
	}
	return nil
}

// Pinner is a Standing on a project that can say whether it names the resource an action is decided on. An
// action on a database inside a container cannot be named by an id that pins no database: May answers no
// for it whatever the policies say, so a comparison of two standings must not read that no as a right absent.
type Pinner interface {
	Pins(action authz.Action) bool
}

// Pins is whether the standing's May is a real answer for the action; a standing that cannot say answers for all.
func Pins(standing Standing, action authz.Action) bool {
	pinner, ok := standing.(Pinner)
	return !ok || pinner.Pins(action)
}
