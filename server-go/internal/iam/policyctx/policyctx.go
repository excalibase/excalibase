// Package policyctx carries, on a request's context, what the policies attached to a person say, for a
// check a handler makes after the gate has let the request in (EXC-979). The gate puts a Checker on the
// context while FEATURE_IAM is on; a context without one is a request the policies have no say in. A check
// that has a Checker and cannot read what it needs answers no, never yes.
package policyctx

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// Checker answers what the policies of one person allow.
type Checker interface {
	// ForProject is what the person may do on the project the id names, in either spelling of a database id
	// or a container's. The answer is read once, on first use; an id that does not resolve, and any read that
	// fails, answer no to everything.
	ForProject(ctx context.Context, userID, projectID string) func(authz.Action) bool
	// ForOrg is what the person may do on one resource of an org: "org", or a project of it.
	ForOrg(ctx context.Context, userID, orgID, resource string) func(authz.Action) bool
}

type contextKey struct{}

// With returns ctx carrying the checker.
func With(ctx context.Context, checker Checker) context.Context {
	return context.WithValue(ctx, contextKey{}, checker)
}

// From is the checker on ctx, or nil when the policies have no say in the request.
func From(ctx context.Context) Checker {
	checker, _ := ctx.Value(contextKey{}).(Checker)
	return checker
}

// ProjectPolicy is what the policies say about the person's access to a project, or nil when they have no say.
func ProjectPolicy(ctx context.Context, userID, projectID string) func(authz.Action) bool {
	if checker := From(ctx); checker != nil {
		return checker.ForProject(ctx, userID, projectID)
	}
	return nil
}

// OrgPolicy is what the policies say about the person's access to one resource of an org, or nil when they
// have no say.
func OrgPolicy(ctx context.Context, userID, orgID, resource string) func(authz.Action) bool {
	if checker := From(ctx); checker != nil {
		return checker.ForOrg(ctx, userID, orgID, resource)
	}
	return nil
}

// Allows is whether the policies allow the person the action on the resource of the org; true when they have no say.
func Allows(ctx context.Context, userID, orgID, resource string, action authz.Action) bool {
	policy := OrgPolicy(ctx, userID, orgID, resource)
	return policy == nil || policy(action)
}

// AllowsProject is whether the policies, where they have a say, allow the person the action on the project.
func AllowsProject(ctx context.Context, userID, projectID string, action authz.Action) bool {
	policy := ProjectPolicy(ctx, userID, projectID)
	return policy == nil || policy(action)
}

// ProjectPolicyOf is ProjectPolicy for a caller that has no request context to carry a checker (a tunnel
// open, a git connection's standing): it answers what the policies of the person say about a project, or
// nil when they have no say.
type ProjectPolicyOf func(ctx context.Context, userID, projectID string) func(authz.Action) bool

// Allowed is whether the policies, where they have a say, allow the person the action on the project.
func (p ProjectPolicyOf) Allowed(ctx context.Context, userID, projectID string, action authz.Action) bool {
	if p == nil {
		return true
	}
	policy := p(ctx, userID, projectID)
	return policy == nil || policy(action)
}
