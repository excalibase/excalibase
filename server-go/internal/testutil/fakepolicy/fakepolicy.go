// Package fakepolicy is a policyctx.Checker whose answers a test sets, so the gates and handlers that step
// aside for the policies are tested without a store (EXC-979).
package fakepolicy

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// Standing is one person's standing with fixed answers.
type Standing struct {
	IsMember bool
	// Err is a read that failed; it makes Member an error and every May a no.
	Err      error
	Allowed  map[authz.Action]bool
	RoleName string
	// Unpinned names actions the standing cannot name a resource for, as a container id does for a database action.
	Unpinned map[authz.Action]bool
}

// Pins implements policyctx.Pinner.
func (s Standing) Pins(action authz.Action) bool { return !s.Unpinned[action] }

// Member implements policyctx.Standing.
func (s Standing) Member() (bool, error) { return s.IsMember && s.Err == nil, s.Err }

// May implements policyctx.Standing.
func (s Standing) May(action authz.Action) bool {
	return s.IsMember && s.Err == nil && s.Allowed[action]
}

// Role implements policyctx.Standing.
func (s Standing) Role() string { return s.RoleName }

// Allow is a standing that may do exactly the actions.
func Allow(actions ...authz.Action) Standing {
	allowed := make(map[authz.Action]bool, len(actions))
	for _, action := range actions {
		allowed[action] = true
	}
	return Standing{IsMember: true, Allowed: allowed, RoleName: policyctx.RoleCustom}
}

// Outsider is a person with no attachment.
func Outsider() Standing { return Standing{} }

// Unreadable is a standing whose policies could not be read.
func Unreadable() Standing { return Standing{Err: policyctx.ErrUnreadable} }

// Checker answers by user id, for projects and orgs alike. A person it does not know is an outsider.
type Checker map[string]Standing

// ForProject implements policyctx.Checker.
func (c Checker) ForProject(_ context.Context, userID, _ string) policyctx.Standing { return c[userID] }

// ForOrg implements policyctx.Checker.
func (c Checker) ForOrg(_ context.Context, userID, _ string) policyctx.Standing { return c[userID] }

// standingList answers a list by one person's fixed standing, for any org.
type standingList struct{ standing Standing }

func (l standingList) Allows(_, _, _ string, action authz.Action) bool { return l.standing.May(action) }

// ForList implements policyctx.ListChecker: the person's standing answers for every org and project.
func (c Checker) ForList(_ context.Context, userID string, _ []string) (policyctx.ProjectList, error) {
	if standing := c[userID]; standing.Err != nil {
		return nil, standing.Err
	}
	return standingList{c[userID]}, nil
}

// On returns ctx carrying the checker, as the gate does while the flag is on, and marked decided
// as it does for a request it allowed.
func (c Checker) On(ctx context.Context) context.Context {
	return policyctx.MarkDecided(policyctx.With(ctx, c))
}

// Split answers for projects and for orgs from separate checkers, for a person whose rights differ between them.
type Split struct{ Projects, Orgs Checker }

// ForProject implements policyctx.Checker.
func (s Split) ForProject(ctx context.Context, userID, projectID string) policyctx.Standing {
	return s.Projects.ForProject(ctx, userID, projectID)
}

// ForOrg implements policyctx.Checker.
func (s Split) ForOrg(ctx context.Context, userID, orgID string) policyctx.Standing {
	return s.Orgs.ForOrg(ctx, userID, orgID)
}

// On returns ctx carrying the checker, marked decided.
func (s Split) On(ctx context.Context) context.Context {
	return policyctx.MarkDecided(policyctx.With(ctx, s))
}
