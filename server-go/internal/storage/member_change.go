package storage

import "github.com/excalibase/provisioning-poc/internal/domain"

// MemberChangeRefusal is why a membership change may not happen, or nil.
// roles must hold the role of every owner of the org and of the member being
// changed; newRole "" is a removal. The accountable owner (accountableID, the
// org's owner_id) is never removed, nor moved below Owner: ownership is
// transferred first. The last-owner answer comes first and the owner-only one
// last, so the first two do not depend on who asks.
func MemberChangeRefusal(roles map[string]string, change MemberChange, newRole, accountableID string) error {
	targetRole, found := roles[change.UserID]
	if !found {
		return ErrOrgMemberNotFound
	}
	isOwner := targetRole == domain.OrgRoleOwner
	losesOwner := isOwner && newRole != domain.OrgRoleOwner
	if losesOwner && ownerCount(roles) <= 1 {
		return ErrLastOwner
	}
	if change.UserID == accountableID && (newRole == "" || losesOwner) {
		return ErrAccountableOwner
	}
	// A caller missing from roles is not an owner: every owner is in it.
	if isOwner && roles[change.ActorID] != domain.OrgRoleOwner {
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
