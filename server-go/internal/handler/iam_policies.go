package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	paramPolicyID    = "policyId"
	errPolicyBody    = "send a name and a document"
	errManagedLocked = "built-in policies are read-only"
	errNotAMember    = "that user is not a member of this organization"
	errIAMSignIn     = "authentication required"
	iamOrgParam      = "orgId"
	routePolicies    = "/policies"
	routePolicyID    = "/{policyId}"
)

// IAMBackend is what the IAM routes need of the store: the writes, the reads and the attachments of one person.
type IAMBackend interface {
	storage.IAMStore
	storage.IAMReader
	iam.GrantSource
}

// IAMHandler serves an org's policies and who holds them. Every change is judged again by the store inside its
// transaction, as of now; the checks here only answer an outsider with 404 and a member without the right with 403.
type IAMHandler struct {
	store    IAMBackend
	members  membership.Getter
	dir      ResourceDirectory
	accounts ServiceAccountBackend
}

func NewIAMHandler(store IAMBackend, members membership.Getter, dir ResourceDirectory) *IAMHandler {
	return &IAMHandler{store: store, members: members, dir: dir}
}

// OrgRoutes mounts the routes under /api/orgs/{orgId}; the gate answers 404 while the feature is off.
func (h *IAMHandler) OrgRoutes(r chi.Router, gate func(http.Handler) http.Handler) {
	r.With(gate).Route("/iam", func(r chi.Router) {
		r.Route(routePolicies, func(r chi.Router) {
			r.Get("/", h.ListPolicies)
			r.Post("/", h.CreatePolicy)
			r.Get(routePolicyID, h.GetPolicy)
			r.Put(routePolicyID, h.EditPolicy)
			r.Delete(routePolicyID, h.DeletePolicy)
			r.Get("/{policyId}/holders", h.ListHolders)
		})
		r.Route("/members/{userId}/policies", func(r chi.Router) {
			r.Get("/", h.ListHeld)
			r.Post("/", h.Attach)
			r.Delete(routePolicyID, h.Detach)
		})
		h.mountServiceAccountRoutes(r)
	})
}

// caller is the signed-in person and the org of the path, once the person is known to hold the action there.
// It answers 404 to someone outside the org and 403 to a member without the right.
func (h *IAMHandler) caller(w http.ResponseWriter, r *http.Request, action authz.Action) (user *domain.User, orgID string, ok bool) {
	user = auth.GetUser(r.Context())
	orgID = chi.URLParam(r, iamOrgParam)
	if user == nil {
		httpError(w, errIAMSignIn, http.StatusUnauthorized)
		return nil, "", false
	}
	member, may := mayInOrg(r.Context(), h.members, orgID, user.ID, action)
	switch {
	case !member:
		httpError(w, errOrgNotFound, http.StatusNotFound)
	case !may:
		httpError(w, errInsufficientPerms, http.StatusForbidden)
	default:
		return user, orgID, true
	}
	return nil, "", false
}

type policyView struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Managed     bool         `json:"managed"`
	Version     int          `json:"version"`
	DenyBearing bool         `json:"denyBearing"`
	Document    iam.Document `json:"document"`
	CreatedBy   string       `json:"createdBy,omitempty"`
	CreatedAt   *time.Time   `json:"createdAt,omitempty"`
	UpdatedAt   *time.Time   `json:"updatedAt,omitempty"`
}

func managedView(policy *iam.Policy) policyView {
	return policyView{ID: policy.ID(), Name: policy.ID(), Managed: true, Version: policy.Version(), DenyBearing: policy.DenyBearing(),
		Document: policy.Document()}
}

func customView(policy *storage.IAMPolicy) (policyView, error) {
	doc, err := iam.ParseDocument(policy.Document)
	if err != nil {
		return policyView{}, err
	}
	return policyView{ID: policy.ID, Name: policy.Name, Version: policy.Version, DenyBearing: policy.DenyBearing, Document: doc,
		CreatedBy: policy.CreatedBy, CreatedAt: &policy.CreatedAt, UpdatedAt: &policy.UpdatedAt}, nil
}

func (h *IAMHandler) ListPolicies(w http.ResponseWriter, r *http.Request) {
	_, orgID, ok := h.caller(w, r, authz.IAMListPolicies)
	if !ok {
		return
	}
	custom, err := h.store.ListPolicies(r.Context(), orgID)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	views := make([]policyView, 0, len(custom)+4)
	for _, policy := range iam.ManagedPolicies() {
		views = append(views, managedView(policy))
	}
	for _, policy := range custom {
		view, err := customView(policy)
		if err != nil {
			writeIAMError(w, err)
			return
		}
		views = append(views, view)
	}
	writeJSON(w, map[string]any{"policies": views})
}

func (h *IAMHandler) GetPolicy(w http.ResponseWriter, r *http.Request) {
	_, orgID, ok := h.caller(w, r, authz.IAMListPolicies)
	if !ok {
		return
	}
	id := chi.URLParam(r, paramPolicyID)
	if managed, isManaged := iam.ManagedByID(id); isManaged {
		writeJSON(w, managedView(managed))
		return
	}
	stored, err := h.store.GetPolicy(r.Context(), orgID, id)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	h.writeCustom(w, http.StatusOK, stored)
}

func (h *IAMHandler) writeCustom(w http.ResponseWriter, status int, stored *storage.IAMPolicy) {
	view, err := customView(stored)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	writeJSONStatus(w, status, view)
}

// policyBody is a name and a document, which stays raw until the policy engine has read it.
type policyBody struct {
	Name     string          `json:"name"`
	Document json.RawMessage `json:"document"`
}

func readPolicyBody(r *http.Request) (policyBody, error) {
	var body policyBody
	decoder := json.NewDecoder(io.LimitReader(r.Body, iam.MaxDocumentBytes*2))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || len(body.Document) == 0 {
		return body, errors.New(errPolicyBody)
	}
	return body, nil
}

// canonicalDocument parses the document, writes every project and database id in its canonical form and encodes it.
func (h *IAMHandler) canonicalDocument(r *http.Request, orgID string, raw json.RawMessage) ([]byte, error) {
	doc, err := iam.ParseDocument(raw)
	if err != nil {
		return nil, err
	}
	if doc, err = normaliseDocument(r.Context(), h.dir, orgID, doc); err != nil {
		return nil, err
	}
	return doc.Encode()
}

func (h *IAMHandler) CreatePolicy(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMWritePolicy)
	if !ok {
		return
	}
	body, err := readPolicyBody(r)
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	encoded, err := h.canonicalDocument(r, orgID, body.Document)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	created, err := h.store.CreatePolicy(r.Context(), storage.PolicyDraft{OrgID: orgID, Name: body.Name, Document: encoded, CreatedBy: user.ID})
	if err != nil {
		writeIAMError(w, err)
		return
	}
	h.writeCustom(w, http.StatusCreated, created)
}

func (h *IAMHandler) EditPolicy(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMWritePolicy)
	if !ok {
		return
	}
	id := chi.URLParam(r, paramPolicyID)
	if _, isManaged := iam.ManagedByID(id); isManaged {
		httpError(w, errManagedLocked, http.StatusForbidden)
		return
	}
	body, err := readPolicyBody(r)
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	encoded, err := h.canonicalDocument(r, orgID, body.Document)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	edited, err := h.store.EditPolicy(r.Context(), storage.PolicyChange{OrgID: orgID, ActorID: user.ID, PolicyID: id}, encoded)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	h.writeCustom(w, http.StatusOK, edited)
}

func (h *IAMHandler) DeletePolicy(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMWritePolicy)
	if !ok {
		return
	}
	id := chi.URLParam(r, paramPolicyID)
	if _, isManaged := iam.ManagedByID(id); isManaged {
		httpError(w, errManagedLocked, http.StatusForbidden)
		return
	}
	err := h.store.DeletePolicy(r.Context(), storage.PolicyChange{OrgID: orgID, ActorID: user.ID, PolicyID: id})
	var usedByKeys *storage.PolicyKeysError
	if errors.As(err, &usedByKeys) {
		writeJSONStatus(w, http.StatusConflict, keysInUseView{Error: storage.ErrPolicyUsedByKeys.Error(), Status: http.StatusConflict, KeyIDs: usedByKeys.KeyIDs})
		return
	}
	if err != nil {
		writeIAMError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// keysInUseView is the 409 for a policy that active access keys carry: the error body plus their IDs.
type keysInUseView struct {
	Error  string   `json:"error"`
	Status int      `json:"status"`
	KeyIDs []string `json:"keyIds"`
}

type holderView struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
	Scope string `json:"scope"`
}

func (h *IAMHandler) ListHolders(w http.ResponseWriter, r *http.Request) {
	_, orgID, ok := h.caller(w, r, authz.IAMListPolicies)
	if !ok {
		return
	}
	ref, err := h.refOf(r, orgID, chi.URLParam(r, paramPolicyID))
	if err != nil {
		writeIAMError(w, err)
		return
	}
	found, err := h.store.PolicyHolders(r.Context(), orgID, ref)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	views := make([]holderView, len(found))
	for i, holder := range found {
		views[i] = holderView{Kind: holder.Kind, ID: holder.ID, Name: holder.Name, Email: holder.Email, Scope: holder.Scope}
	}
	writeJSON(w, map[string]any{"holders": views})
}

// refOf names a built-in policy, or a custom policy of the org that exists.
func (h *IAMHandler) refOf(r *http.Request, orgID, id string) (storage.PolicyRef, error) {
	if _, isManaged := iam.ManagedByID(id); isManaged {
		return storage.PolicyRef{Managed: id}, nil
	}
	if _, err := h.store.GetPolicy(r.Context(), orgID, id); err != nil {
		return storage.PolicyRef{}, err
	}
	return storage.PolicyRef{CustomID: id}, nil
}

// writeIAMError answers a refused change with its reason. A failure that is not a refusal is logged and answered
// plainly, without its text.
func writeIAMError(w http.ResponseWriter, err error) {
	var invalid *iam.DocumentError
	status, message := refusalOf(err)
	if errors.As(err, &invalid) {
		status, message = http.StatusBadRequest, invalid.Error()
	}
	if status == http.StatusInternalServerError {
		log.Printf("iam: %v", err)
	}
	httpError(w, message, status)
}
