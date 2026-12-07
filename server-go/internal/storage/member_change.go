package storage

import "github.com/excalibase/provisioning-poc/internal/domain"

// MemberChangeRefusal is why a membership change may not happen, or nil.
// roles must hold the role of every owner of the org and of the member being
// changed; newRole "" is a removal. The last-owner answer comes before the
// owner-only one, so it does not depend on who asks.
func MemberChangeRefusal(roles map[string]string, change MemberChange, newRole string) error {
	targetRole, found := roles[change.UserID]
	if !found {
		return ErrOrgMemberNotFound
	}
	if targetRole != domain.OrgRoleOwner {
		return nil
	}
	if newRole != domain.OrgRoleOwner && ownerCount(roles) <= 1 {
		return ErrLastOwner
	}
	// A caller missing from roles is not an owner: every owner is in it.
	if roles[change.ActorID] != domain.OrgRoleOwner {
		return ErrOwnerOnly
	}
	return nil
}

func ownerCount(roles map[string]string) int {
	count := 0
	for _, role := range roles {
		if role == domain.OrgRoleOwner {
			count++
		}
	}
	return count
}
