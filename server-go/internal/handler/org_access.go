package handler

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

type orgMemberLookup interface{ membership.Getter }

// orgResource is the org itself, as a policy names it.
const orgResource = "org"

// mayInOrg reports whether the user belongs to the org and whether the role
// they hold there holds the action on the org. A failed lookup reads as no
// membership. Where policies have a say (FEATURE_IAM), they must allow it too.
func mayInOrg(ctx context.Context, members orgMemberLookup, orgID, userID string, action authz.Action) (member, may bool) {
	return mayInOrgOn(ctx, members, orgID, orgResource, userID, action)
}

// mayInOrgOn is mayInOrg for an action on one resource of the org: the org, or a project of it.
func mayInOrgOn(ctx context.Context, members orgMemberLookup, orgID, resource, userID string, action authz.Action) (member, may bool) {
	found, err := membership.Of(ctx, members, orgID, userID)
	if err != nil || found == nil {
		return false, false
	}
	return true, found.Holds(action) && policyctx.Allows(ctx, userID, orgID, resource, action)
}

// orgIDsOf is the set of orgs the user belongs to. A failed lookup is an empty
// set, so a list filtered by it shows nothing rather than everything.
func orgIDsOf(ctx context.Context, src membership.OrgLister, userID string) map[string]bool {
	orgs, _ := membership.OrgsOf(ctx, src, userID)
	ids := make(map[string]bool, len(orgs))
	for _, org := range orgs {
		ids[org.ID] = true
	}
	return ids
}

// policyAllowsProject is whether the policies, where they have a say, allow the person the action on the project.
func policyAllowsProject(ctx context.Context, userID, projectID string, action authz.Action) bool {
	return policyctx.AllowsProject(ctx, userID, projectID, action)
}
