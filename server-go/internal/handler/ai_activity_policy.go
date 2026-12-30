package handler

import (
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/middleware"
)

const errRevokeFailed = "revoke failed"

// mayRevokeUnderPolicies is the relational check while the policies decide: the owner of the token is a member
// of the project, and the caller's own access contains everything the owner's holds, on the project, on its
// databases and on the org, so nobody revokes the credential of someone who can do more than they can. No
// stored role is compared.
func (h *AIActivityHandler) mayRevokeUnderPolicies(w http.ResponseWriter, r *http.Request, access *middleware.ProjectAccess, token *domain.AccessToken) bool {
	ctx := r.Context()
	projectID := chi.URLParam(r, projectParam)
	if domain.IsContainerID(projectID) {
		// A container id names none of its databases, so the owner's database rights cannot be compared.
		httpError(w, "revoke this token through the id of the database it is for", http.StatusConflict)
		return false
	}
	owner := policyctx.ProjectStanding(ctx, token.UserID, projectID)
	ownerOrg := policyctx.OrgStanding(ctx, token.UserID, access.OrgID())
	caller := auth.GetUser(ctx)
	if caller == nil || owner == nil || ownerOrg == nil {
		httpError(w, errRevokeFailed, http.StatusInternalServerError)
		return false
	}
	callerOrg := policyctx.OrgStanding(ctx, caller.ID, access.OrgID())
	if callerOrg == nil {
		httpError(w, errRevokeFailed, http.StatusInternalServerError)
		return false
	}
	member, err := owner.Member()
	for _, org := range []policyctx.Standing{ownerOrg, callerOrg} {
		if _, orgErr := org.Member(); orgErr != nil {
			err = orgErr
		}
	}
	switch {
	case err != nil:
		log.Printf("ai activity: read the policies of the token's owner: %v", err)
		overbreak.NothingRan(w)
		w.Header().Set(headerRetryAfter, "5")
		httpError(w, "service temporarily unavailable", http.StatusServiceUnavailable)
		return false
	case !member:
		httpError(w, "the token's owner is not a member of this organization", http.StatusForbidden)
		return false
	case !(containment{holder: access.Standing, other: owner, holderOrg: callerOrg, otherOrg: ownerOrg}).holds():
		httpError(w, "only someone whose access covers the token owner's may revoke it", http.StatusForbidden)
		return false
	}
	return true
}

// containment compares what two people may do: on the project, on the org for the actions the org decides, and
// on a database only when the project id pins one.
type containment struct{ holder, other, holderOrg, otherOrg policyctx.Standing }

// holds is whether the holder may do every action the other may. An action inside a database that the id
// names no database for cannot be compared, so it is refused, never read as a right the other lacks.
func (c containment) holds() bool {
	for _, action := range authz.All() {
		holder, other := c.holder, c.other
		switch {
		case decision.OrgLevel(action):
			holder, other = c.holderOrg, c.otherOrg
		case policyctx.Pins(other, action):
		case action == authz.DatabaseCreate:
			// A database id never names the container a database is created in; that right is not compared here.
			continue
		default:
			return false
		}
		if other.May(action) && !holder.May(action) {
			return false
		}
	}
	return true
}
