package handler

import (
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/middleware"
)

const errRevokeFailed = "revoke failed"

// mayRevokeUnderPolicies is the relational check while the policies decide: the owner of the token is a member
// of the project, and the caller's own access contains everything the owner's holds, so nobody revokes the
// credential of someone who can do more than they can. No stored role is compared.
func (h *AIActivityHandler) mayRevokeUnderPolicies(w http.ResponseWriter, r *http.Request, access *middleware.ProjectAccess, token *domain.AccessToken) bool {
	owner := policyctx.ProjectStanding(r.Context(), token.UserID, chi.URLParam(r, projectParam))
	if owner == nil {
		httpError(w, errRevokeFailed, http.StatusInternalServerError)
		return false
	}
	member, err := owner.Member()
	switch {
	case err != nil:
		log.Printf("ai activity: read the policies of the token's owner: %v", err)
		w.Header().Set(headerRetryAfter, "5")
		httpError(w, "service temporarily unavailable", http.StatusServiceUnavailable)
		return false
	case !member:
		httpError(w, "the token's owner is not a member of this organization", http.StatusForbidden)
		return false
	case !coversAll(access.Standing, owner):
		httpError(w, "only someone whose access covers the token owner's may revoke it", http.StatusForbidden)
		return false
	}
	return true
}

// coversAll is whether the holder may do every action the other may.
func coversAll(holder, other policyctx.Standing) bool {
	for _, action := range authz.All() {
		if other.May(action) && !holder.May(action) {
			return false
		}
	}
	return true
}
