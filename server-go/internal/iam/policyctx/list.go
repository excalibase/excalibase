package policyctx

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// ProjectList decides, for a list, each project against grants read once for the whole request.
type ProjectList interface {
	// Allows is whether the person may do the action on the project container of that org, or for an action
	// about a database inside it, on the database the key names; it reads nothing. An org the list was not
	// built for is no.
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
