package handler

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// serviceAccountSelf is what a service account's key reads of itself: who it is and the one org it belongs to.
type serviceAccountSelf struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	OrgID string `json:"orgId"`
}

// WhoAmI answers a service account from the permit its decision gave, and everyone else as Me does.
func (h *AuthHandler) WhoAmI(w http.ResponseWriter, r *http.Request) {
	if permit, ok := auth.ServiceAccountPermitOf(r.Context()); ok {
		writeJSON(w, serviceAccountSelf{Kind: "service_account", ID: permit.AccountID, OrgID: permit.OrgID})
		return
	}
	if auth.SecondStepEnrolmentPending(r.Context()) {
		writeJSON(w, heldStaffSelf{User: auth.GetUser(r.Context()), MFAEnrollmentRequired: true})
		return
	}
	h.Me(w, r)
}

// heldStaffSelf is platform staff held at the two-step enrolment step (EXC-990): Studio shows only that page.
type heldStaffSelf struct {
	*domain.User
	MFAEnrollmentRequired bool `json:"mfaEnrollmentRequired"`
}
