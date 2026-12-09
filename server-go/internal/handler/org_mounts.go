package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"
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

// mountIAMRoutes is a no-op while no IAM handler is wired, and on the handler-less value route tests build.
func (h *OrgHandler) mountIAMRoutes(r chi.Router) {
	if h != nil && h.iam != nil {
		h.iam.OrgRoutes(r, h.iamGate)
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
