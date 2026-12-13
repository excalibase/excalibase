package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
)

// myAccessActions are the actions Studio asks about to hide a button the
// person cannot use. Each is answered by the same check the server applies
// when the call is made, so the screen cannot promise what the API refuses.
var myAccessActions = []authz.Action{
	authz.OrgUpdate,
	authz.OrgDelete,
	authz.IAMInviteMember,
	authz.IAMUpdateMember,
	authz.IAMRemoveMember,
	authz.IAMManageProjectMembers,
	authz.IAMWritePolicy,
	authz.ProjectCreate,
	authz.ProjectDelete,
	authz.ProjectSetDeletionProtection,
}

// MyAccess answers which of the listed actions the caller may do in the org.
// It is a hint for the screen only; every route still decides for itself.
func (h *OrgHandler) MyAccess(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, iamOrgParam)
	if policiesUnreadable(w, r, user.ID, orgID) {
		return
	}
	actions := make(map[string]bool, len(myAccessActions))
	for _, action := range myAccessActions {
		member, may := mayInOrg(r.Context(), h.orgStore, orgID, user.ID, action)
		if !member {
			httpError(w, errOrgNotFound, http.StatusNotFound)
			return
		}
		actions[string(action)] = may
	}
	writeJSON(w, map[string]any{"actions": actions})
}
