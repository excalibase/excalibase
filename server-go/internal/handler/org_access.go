package handler

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

type orgMemberLookup interface{ membership.Getter }

// mayInOrg reports whether the user belongs to the org and whether the role
// they hold there holds the action. A failed lookup reads as no membership.
func mayInOrg(ctx context.Context, members orgMemberLookup, orgID, userID string, action authz.Action) (member, may bool) {
	found, err := membership.Of(ctx, members, orgID, userID)
	if err != nil || found == nil {
		return false, false
	}
	return true, found.Holds(action)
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
