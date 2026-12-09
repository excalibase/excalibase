// Package policyctx carries, on a request's context, what the policies attached to a person say, for a
// check a handler makes after the gate has let the request in (EXC-979). The gate puts a Checker on the
// context while FEATURE_IAM is on; a context without one is a request the policies have no say in. A check
// that has a Checker and cannot read what it needs answers no, never yes.
package policyctx

import (
	"context"
	"errors"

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

// Without returns ctx carrying no checker: a read of the role alone, for a decision that acts for good on a lost
// role and so must not be moved by a policy, which narrows a use and revokes nothing.
func Without(ctx context.Context) context.Context {
	return context.WithValue(ctx, contextKey{}, nil)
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

// ErrUnreadable is a policy answer that could not be read: the store was down or slow. It is never a "no": a
// caller that would act for good on a refusal (revoke a key, turn off a connection) must stop and retry instead.
var ErrUnreadable = errors.New("the policies could not be read")

// ProjectPolicyOf asks, for a caller that has no request context to carry a checker (a tunnel open, a git
// connection's standing), whether the policies of the person allow the action on the project. A source that
// has no say (the flag is off) answers true; a read that failed answers ErrUnreadable, never false.
type ProjectPolicyOf func(ctx context.Context, userID, projectID string, action authz.Action) (bool, error)

// Allowed is whether the policies, where they have a say, allow the person the action on the project.
func (p ProjectPolicyOf) Allowed(ctx context.Context, userID, projectID string, action authz.Action) (bool, error) {
	if p == nil {
		return true, nil
	}
	return p(ctx, userID, projectID, action)
}

// ProjectList decides, for a list, each project against grants read once for the whole request.
type ProjectList interface {
	// Allows is whether the person may do the action on the project container of that org, or for an action
	// about a database inside it, on the database the key names; it reads nothing.
	Allows(orgID, containerID, databaseKey string, action authz.Action) bool
}

// ListChecker is a Checker that can read the grants of a person in several orgs at once.
type ListChecker interface {
	// ForList reads the person's grants in each org once; any read that fails is ErrUnreadable.
	ForList(ctx context.Context, userID string, orgIDs []string) (ProjectList, error)
}

// ListPolicy is what the policies say about the projects of the orgs, read once, or nil when they have no say.
// A checker that cannot read for a list is an error, never a shorter list.
func ListPolicy(ctx context.Context, userID string, orgIDs []string) (ProjectList, error) {
	checker := From(ctx)
	if checker == nil {
		return nil, nil
	}
	lister, ok := checker.(ListChecker)
	if !ok {
		return nil, ErrUnreadable
	}
	return lister.ForList(ctx, userID, orgIDs)
}

// ListAllows is whether the list, where the policies have a say, allows the action on the project.
func ListAllows(list ProjectList, orgID, containerID, databaseKey string, action authz.Action) bool {
	return list == nil || list.Allows(orgID, containerID, databaseKey, action)
}
