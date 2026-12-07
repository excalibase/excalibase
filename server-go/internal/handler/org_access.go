package handler

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

type orgMemberLookup interface {
	GetOrgMember(ctx context.Context, orgID, userID string) (*domain.OrgMember, error)
}

// mayInOrg reports whether the user belongs to the org and whether the role
// they hold there holds the action. A failed lookup reads as no membership.
func mayInOrg(ctx context.Context, members orgMemberLookup, orgID, userID string, action authz.Action) (member, may bool) {
	found, err := members.GetOrgMember(ctx, orgID, userID)
	if err != nil || found == nil {
		return false, false
	}
	return true, routepolicy.RoleHolds(found.Role, action)
}
