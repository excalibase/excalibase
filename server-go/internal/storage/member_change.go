package storage

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// MemberChangeRefusal is why a membership change may not happen, or nil.
// roles must hold the role of every owner of the org and of the member being
// changed; newRole "" is a removal. The accountable owner (accountableID, the
// org's owner_id) is never removed, nor moved below Owner: ownership is
// transferred first. A role that moved is answered first and the owner-only rule
// last, so what comes before it does not depend on who asks.
func MemberChangeRefusal(roles map[string]string, change MemberChange, newRole, accountableID string) error {
	targetRole, found := roles[change.UserID]
	if !found {
		return ErrOrgMemberNotFound
	}
	if err := SeenRoleRefusal(targetRole, "", change.SeenRole); err != nil {
		return err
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

// SeenRoleRefusal refuses a change asked from a list that no longer says what the person holds. A person
// without a row is listed as custom whatever they hold org-wide, so a caller may name that built-in policy
// too: "custom:AdminAccess", or "custom:" for none.
func SeenRoleRefusal(rowRole, orgWidePolicy, seen string) error {
	if rowRole == "" {
		rowRole = policyctx.RoleCustom
		if policy, named := strings.CutPrefix(seen, policyctx.RoleCustom+":"); named && policy == orgWidePolicy {
			return nil
		}
	}
	if seen != "" && seen != rowRole {
		return ErrRoleMoved
	}
	return nil
}
