package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	errAttachBody = "send a policy and a scope"
	errScopeQuery = "name the scope of the attachment in the scope query"
)

type heldView struct {
	Policy      string `json:"policy"`
	Managed     bool   `json:"managed"`
	Scope       string `json:"scope"`
	Version     int    `json:"version,omitempty"`
	DenyBearing bool   `json:"denyBearing"`
}

// ListHeld lists what one member holds. Someone who holds nothing in the org is no member and is a 404.
func (h *IAMHandler) ListHeld(w http.ResponseWriter, r *http.Request) {
	_, orgID, ok := h.caller(w, r, authz.IAMListPolicies)
	if !ok {
		return
	}
	attachments, err := h.store.Attachments(r.Context(), orgID, chi.URLParam(r, paramMemberID))
	if err != nil {
		writeIAMError(w, err)
		return
	}
	if len(attachments) == 0 {
		httpError(w, errNotAMember, http.StatusNotFound)
		return
	}
	views := make([]heldView, len(attachments))
	for i, held := range attachments {
		views[i] = heldView{Policy: held.Managed + held.CustomID, Managed: held.Managed != "", Scope: held.Scope, Version: held.Version, DenyBearing: held.DenyBearing}
	}
	writeJSON(w, map[string]any{"attachments": views})
}

type attachBody struct {
	Policy string `json:"policy"`
	Scope  string `json:"scope"`
}

type memberAttachBody struct {
	attachBody
	// SeenRole is the role the caller saw in the member list. Optional.
	SeenRole string `json:"seenRole"`
}

// Attach gives a member a policy. The store refuses someone who never accepted an invite, and a change that gives
// more than the caller holds.
func (h *IAMHandler) Attach(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMUpdateMember)
	if !ok {
		return
	}
	var body memberAttachBody
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.Policy == "" || body.Scope == "" {
		httpError(w, errAttachBody, http.StatusBadRequest)
		return
	}
	change, err := h.attachment(r, orgID, user.ID, body.Policy, body.Scope)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	change.SeenRole = body.SeenRole
	if err := h.store.AttachPolicy(r.Context(), change); err != nil {
		writeIAMError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Detach takes a policy from a member at the scope in the query.
func (h *IAMHandler) Detach(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMUpdateMember)
	if !ok {
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		httpError(w, errScopeQuery, http.StatusBadRequest)
		return
	}
	change, err := h.attachment(r, orgID, user.ID, chi.URLParam(r, paramPolicyID), scope)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	if err := h.store.DetachPolicy(r.Context(), change); err != nil {
		writeIAMError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// attachment is one change as the store takes it: the policy by its kind, the scope in its canonical form.
func (h *IAMHandler) attachment(r *http.Request, orgID, actorID, policy, scope string) (storage.AttachmentChange, error) {
	ref, canonical, err := h.policyAndScope(r, orgID, policy, scope)
	if err != nil {
		return storage.AttachmentChange{}, err
	}
	return storage.AttachmentChange{MemberChange: memberChange(r, orgID, actorID), Policy: ref, Scope: canonical}, nil
}

// policyAndScope names the policy by its kind and writes the scope in its canonical form.
func (h *IAMHandler) policyAndScope(r *http.Request, orgID, policy, scope string) (storage.PolicyRef, string, error) {
	canonical, err := normaliseScope(r.Context(), h.dir, orgID, scope)
	if err != nil {
		return storage.PolicyRef{}, "", err
	}
	if _, isManaged := iam.ManagedByID(policy); isManaged {
		return storage.PolicyRef{Managed: policy}, canonical, nil
	}
	return storage.PolicyRef{CustomID: policy}, canonical, nil
}
