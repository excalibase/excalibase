package handler

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// SetCredits mounts the credit routes under each org.
func (h *OrgHandler) SetCredits(credits *CreditsHandler, gate func(http.Handler) http.Handler) {
	h.credits, h.creditsGate = credits, gate
}

// SetPlanBudget mounts the plan-budget read under each org.
func (h *OrgHandler) SetPlanBudget(planBudget *PlanBudgetHandler, gate func(http.Handler) http.Handler) {
	h.planBudget, h.planBudgetGate = planBudget, gate
}

// mountCreditRoutes is a no-op while no credit handler is wired, and on the
// handler-less value route tests build.
func (h *OrgHandler) mountCreditRoutes(r chi.Router) {
	if h != nil && h.credits != nil {
		h.credits.OrgRoutes(r, h.creditsGate)
	}
}

// mountOrgSubroutes mounts what other handlers serve under each org.
func (h *OrgHandler) mountOrgSubroutes(r chi.Router) {
	h.mountCreditRoutes(r)
	h.mountPlanBudgetRoutes(r)
	h.mountRetainedBackupRoutes(r)
	h.mountIAMRoutes(r)
	r.Get("/my-access", h.MyAccess)
}

// SuspendedWriteGuard is the refusal of writes to an org whose owner is suspended, for routes other handlers serve.
func (h *OrgHandler) SuspendedWriteGuard() func(http.Handler) http.Handler {
	return h.refuseSuspendedMemberWrites
}

// RequireOrgAction refuses a caller whose org role lacks the action before the handler reads the body:
// someone outside the org gets 404, a member without the role 403.
func (h *OrgHandler) RequireOrgAction(action authz.Action) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := auth.GetUser(r.Context())
			orgID := chi.URLParam(r, iamOrgParam)
			if user == nil || !h.hasOrgPermission(r, orgID, user.ID, action) {
				userID := ""
				if user != nil {
					userID = user.ID
				}
				h.denyOrgAction(w, r, orgID, userID, errInsufficientPerms)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// mountIAMRoutes is a no-op while no IAM handler is wired, and on the handler-less value route tests build.
func (h *OrgHandler) mountIAMRoutes(r chi.Router) {
	if h != nil && h.iam != nil {
		h.iam.OrgRoutes(r.With(h.refuseSuspendedIAMDeletes), h.iamGate)
	}
}

// SetIAM mounts the policy routes under each org, behind the gate.
func (h *OrgHandler) SetIAM(iam *IAMHandler, gate func(http.Handler) http.Handler) {
	h.iam, h.iamGate = iam, gate
}

// SetRetainedBackups mounts the read-only list of held service backups under each org.
func (h *OrgHandler) SetRetainedBackups(retained *RetainedBackupsHandler, gate func(http.Handler) http.Handler) {
	h.retainedBackups, h.retainedBackupsGate = retained, gate
}

// mountRetainedBackupRoutes is a no-op while no held-backups handler is wired.
func (h *OrgHandler) mountRetainedBackupRoutes(r chi.Router) {
	if h != nil && h.retainedBackups != nil {
		h.retainedBackups.OrgRoutes(r, h.retainedBackupsGate)
	}
}

// mountPlanBudgetRoutes is a no-op while no plan-budget handler is wired.
func (h *OrgHandler) mountPlanBudgetRoutes(r chi.Router) {
	if h != nil && h.planBudget != nil {
		h.planBudget.OrgRoutes(r, h.planBudgetGate)
	}
}

// changesWhoHoldsWhat is whether a DELETE under /iam detaches a policy from a member or from a service account. Revoking
// a key and deleting an account only take access away and stay open.
func changesWhoHoldsWhat(path string) bool {
	return strings.Contains(path, "/members/") || strings.Contains(path, "/service-accounts/") && strings.Contains(path, "/policies/")
}

// refuseSuspendedIAMDeletes is the suspended-org guard for the deletes of the IAM routes. The org's own guard lets a
// DELETE through so a member can clean up, but a detach changes who may do what, so it is a write like removing a
// member. Deleting a policy nobody holds changes no one's access and stays open. Someone outside the org still meets the handler's 404.
func (h *OrgHandler) refuseSuspendedIAMDeletes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := auth.GetUser(r.Context())
		if r.Method != http.MethodDelete || user == nil || !changesWhoHoldsWhat(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		orgID := chi.URLParam(r, iamOrgParam)
		member, err := membership.Of(r.Context(), h.orgStore, orgID, user.ID)
		switch {
		case membership.IsAbsent(err), err == nil && member == nil:
			next.ServeHTTP(w, r)
		case err != nil:
			writeOrgGuardError(w, fmt.Errorf("%w: read the membership: %w", orgguard.ErrCheckUnavailable, err))
		case h.orgAllowsChange(w, r, orgID):
			next.ServeHTTP(w, r)
		}
	})
}
