package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ListAccountPolicies lists what one account holds, a disabled account too.
func (h *IAMHandler) ListAccountPolicies(w http.ResponseWriter, r *http.Request) {
	_, orgID, ok := h.caller(w, r, authz.IAMListServiceAccounts)
	if !ok {
		return
	}
	held, err := h.accounts.ListServiceAccountPolicies(r.Context(), orgID, chi.URLParam(r, paramAccountID))
	if err != nil {
		writeIAMError(w, err)
		return
	}
	views := make([]heldView, len(held))
	for i, one := range held {
		views[i] = heldView{Policy: one.Policy.Managed + one.Policy.CustomID, Managed: one.Policy.Managed != "", Scope: one.Scope,
			Version: one.Version, DenyBearing: one.DenyBearing}
	}
	writeJSON(w, map[string]any{"attachments": views})
}

// AttachAccountPolicy gives an account a policy. The store refuses a change that gives more than the caller holds.
func (h *IAMHandler) AttachAccountPolicy(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMUpdateMember)
	if !ok {
		return
	}
	var body attachBody
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.Policy == "" || body.Scope == "" {
		httpError(w, errAttachBody, http.StatusBadRequest)
		return
	}
	change, err := h.accountChange(r, orgID, user.ID, body.Policy, body.Scope)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	if err := h.accounts.AttachServiceAccountPolicy(r.Context(), change); err != nil {
		writeIAMError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DetachAccountPolicy takes a policy from an account at the scope in the query.
func (h *IAMHandler) DetachAccountPolicy(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMUpdateMember)
	if !ok {
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		httpError(w, errScopeQuery, http.StatusBadRequest)
		return
	}
	change, err := h.accountChange(r, orgID, user.ID, chi.URLParam(r, paramPolicyID), scope)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	if err := h.accounts.DetachServiceAccountPolicy(r.Context(), change); err != nil {
		writeIAMError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *IAMHandler) accountChange(r *http.Request, orgID, actorID, policy, scope string) (storage.ServiceAccountPolicyChange, error) {
	ref, canonical, err := h.policyAndScope(r, orgID, policy, scope)
	if err != nil {
		return storage.ServiceAccountPolicyChange{}, err
	}
	return storage.ServiceAccountPolicyChange{OrgID: orgID, ActorID: actorID, ServiceAccountID: chi.URLParam(r, paramAccountID),
		Policy: ref, Scope: canonical}, nil
}
