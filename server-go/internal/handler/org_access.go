package handler

import (
	"context"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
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

// mayCreateInOrg answers and returns false unless the person may do the creating action in the org: 503 when the
// policies decide and cannot be read, 403 when they may not.
func mayCreateInOrg(w http.ResponseWriter, r *http.Request, members orgMemberLookup, orgID, userID string, action authz.Action) bool {
	if policiesUnreadable(w, r, userID, orgID) {
		return false
	}
	if _, may := mayInOrg(r.Context(), members, orgID, userID, action); !may {
		httpError(w, "insufficient org role to create a project (owner/admin required)", http.StatusForbidden)
		return false
	}
	return true
}

// policiesUnreadable answers 503 and reports true when the policies decide for the request and those of the person
// in the org cannot be read, so a store outage is never told as a refusal or an absent org. It is a no-op while the
// roles decide.
func policiesUnreadable(w http.ResponseWriter, r *http.Request, userID, orgID string) bool {
	standing := policyctx.OrgStanding(r.Context(), userID, orgID)
	if standing == nil {
		return false
	}
	if _, err := standing.Member(); err == nil {
		return false
	}
	w.Header().Set(headerRetryAfter, "5")
	httpError(w, "service temporarily unavailable", http.StatusServiceUnavailable)
	return true
}
