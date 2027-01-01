package handler

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

const paramMemberID = "userId"

const (
	errRoleBeyondActor      = "you cannot give somebody more rights than you have; choose a lower role, or ask an owner"
	errRoleChangeNotAllowed = "you may no longer change members or roles in this organization; ask an owner"
)

// querySeenRole carries, on a DELETE, the role the caller saw in the member list. Optional.
const querySeenRole = "seenRole"

// memberChange names the member in the path and the caller changing them.
func memberChange(r *http.Request, orgID, actorID string) storage.MemberChange {
	return storage.MemberChange{OrgID: orgID, ActorID: actorID, UserID: chi.URLParam(r, paramMemberID),
		SeenRole: r.URL.Query().Get(querySeenRole)}
}

// isLeaving is a person removing themself, which every member may do. A key with a policy of its own is held to
// that policy.
func isLeaving(r *http.Request, member storage.MemberChange) bool {
	return member.UserID == member.ActorID && !auth.GetToken(r.Context()).HasKeyPolicy()
}

func (h *OrgHandler) isMemberOf(r *http.Request, orgID, userID string) bool {
	member, err := membership.Of(r.Context(), h.orgStore, orgID, userID)
	return err == nil && member != nil
}

// everyMember is the member rows and, as custom, the people who hold attachments without one.
func (h *OrgHandler) everyMember(ctx context.Context, orgID string) ([]*domain.OrgMember, error) {
	members, err := membership.Members(ctx, h.orgStore, orgID)
	if err != nil {
		return nil, err
	}
	rowless, err := h.orgStore.ListRowlessPrincipals(ctx, orgID)
	if err != nil {
		return nil, err
	}
	listed := make(map[string]bool, len(members))
	for _, member := range members {
		listed[member.UserID] = true
	}
	for _, person := range rowless {
		// The two reads are not one snapshot: a person who just lost their row is in both.
		if !listed[person.UserID] {
			members = append(members, &domain.OrgMember{OrgID: orgID, UserID: person.UserID,
				Role: policyctx.RoleCustom, Email: person.Email, Username: person.Username})
		}
	}
	return members, nil
}

// removeMember removes a member row or, for a person without one, everything they hold.
func (h *OrgHandler) removeMember(ctx context.Context, member storage.MemberChange) error {
	err := h.orgStore.RemoveOrgMember(ctx, member)
	if !errors.Is(err, storage.ErrOrgMemberNotFound) {
		return err
	}
	err = h.orgStore.RemovePrincipal(ctx, member)
	if errors.Is(err, storage.ErrUserNotFound) || errors.Is(err, storage.ErrOrgNotFound) {
		return storage.ErrOrgMemberNotFound
	}
	return err
}

func (h *OrgHandler) RemoveOrgMember(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, keyOrgID)

	member := memberChange(r, orgID, user.ID)
	leaving := isLeaving(r, member)
	if !(leaving && h.isMemberOf(r, orgID, user.ID)) && !h.hasOrgPermission(r, orgID, user.ID, authz.IAMRemoveMember) {
		h.denyOrgAction(w, r, orgID, user.ID, errInsufficientPerms)
		return
	}
	if !h.orgAllowsChange(w, r, orgID) {
		return
	}

	if err := h.removeMember(r.Context(), member); err != nil {
		// The only owner is the accountable one, who is told what to do about it.
		if leaving && errors.Is(err, storage.ErrLastOwner) {
			err = storage.ErrAccountableOwner
		}
		writeOrgMemberChangeError(w, err, "failed to remove member")
		return
	}
	writeJSON(w, map[string]string{statusKey: "removed"})
}

// writeOrgMemberChangeError answers a refused membership change with its
// reason and anything else with a plain failure.
func writeOrgMemberChangeError(w http.ResponseWriter, err error, failure string) {
	switch {
	case errors.Is(err, credgen.ErrStale):
		httpError(w, staleSignIn, http.StatusUnauthorized)
	case errors.Is(err, storage.ErrOrgMemberNotFound), errors.Is(err, storage.ErrOrgNotFound):
		httpError(w, storage.ErrOrgMemberNotFound.Error(), http.StatusNotFound)
	case errors.Is(err, storage.ErrAccountableOwner):
		httpError(w, storage.ErrAccountableOwner.Error(), http.StatusConflict)
	case errors.Is(err, storage.ErrLastOwner):
		httpError(w, storage.ErrLastOwner.Error(), http.StatusConflict)
	case errors.Is(err, storage.ErrRoleMoved):
		httpError(w, storage.ErrRoleMoved.Error(), http.StatusConflict)
	case errors.Is(err, storage.ErrDeniedRemoval):
		httpError(w, storage.ErrDeniedRemoval.Error(), http.StatusForbidden)
	case errors.Is(err, storage.ErrOwnerOnly):
		httpError(w, storage.ErrOwnerOnly.Error(), http.StatusForbidden)
	case errors.Is(err, storage.ErrBeyondActor):
		httpError(w, errRoleBeyondActor, http.StatusForbidden)
	case errors.Is(err, storage.ErrActorNotAllowed):
		httpError(w, errRoleChangeNotAllowed, http.StatusForbidden)
	default:
		log.Printf("org member change: %v", err)
		httpError(w, failure, http.StatusInternalServerError)
	}
}
