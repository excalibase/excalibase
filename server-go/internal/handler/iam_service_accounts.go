package handler

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	paramAccountID      = "accountId"
	paramKeyID          = "keyId"
	routeServiceAccount = "/service-accounts"
	routeAccountID      = "/{accountId}"
	routeKeyID          = "/{keyId}"
	errAccountBody      = "send a name"
)

// ServiceAccountBackend is what the service account routes need of the store.
type ServiceAccountBackend interface {
	storage.ServiceAccountStore
	storage.ServiceAccountActing
	storage.ServiceAccountPolicyStore
}

// WithServiceAccounts mounts the service account routes beside the policy routes.
func (h *IAMHandler) WithServiceAccounts(accounts ServiceAccountBackend) *IAMHandler {
	h.accounts = accounts
	return h
}

// mountServiceAccountRoutes is a no-op while no service account store is wired.
func (h *IAMHandler) mountServiceAccountRoutes(r chi.Router) {
	if h.accounts == nil {
		return
	}
	r.Route(routeServiceAccount, func(r chi.Router) {
		r.Get("/", h.ListAccounts)
		r.Post("/", h.CreateAccount)
		r.Get(routeAccountID, h.GetAccount)
		r.Delete(routeAccountID, h.DeleteAccount)
		r.Post(routeAccountID+"/disable", h.DisableAccount)
		r.Post(routeAccountID+"/enable", h.EnableAccount)
		r.Route(routeAccountID+"/keys", func(r chi.Router) {
			r.Get("/", h.ListAccountKeys)
			r.Post("/", h.CreateAccountKey)
			r.Delete(routeKeyID, h.RevokeAccountKey)
		})
		r.Route(routeAccountID+"/policies", func(r chi.Router) {
			r.Get("/", h.ListAccountPolicies)
			r.Post("/", h.AttachAccountPolicy)
			r.Delete(routePolicyID, h.DetachAccountPolicy)
		})
	})
}

func (h *IAMHandler) ListAccounts(w http.ResponseWriter, r *http.Request) {
	_, orgID, ok := h.caller(w, r, authz.IAMListServiceAccounts)
	if !ok {
		return
	}
	accounts, err := h.accounts.ListServiceAccounts(r.Context(), orgID)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	writeJSON(w, map[string]any{"serviceAccounts": accounts})
}

func (h *IAMHandler) GetAccount(w http.ResponseWriter, r *http.Request) {
	_, orgID, ok := h.caller(w, r, authz.IAMListServiceAccounts)
	if !ok {
		return
	}
	account, err := h.findAccount(r, orgID)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	writeJSON(w, account)
}

// findAccount is the org's account of the path, or ErrServiceAccountNotFound.
func (h *IAMHandler) findAccount(r *http.Request, orgID string) (*domain.ServiceAccount, error) {
	accounts, err := h.accounts.ListServiceAccounts(r.Context(), orgID)
	if err != nil {
		return nil, err
	}
	id := chi.URLParam(r, paramAccountID)
	for _, account := range accounts {
		if account.ID == id {
			return account, nil
		}
	}
	return nil, storage.ErrServiceAccountNotFound
}

func (h *IAMHandler) CreateAccount(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMCreateServiceAccount)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.Name == "" {
		httpError(w, errAccountBody, http.StatusBadRequest)
		return
	}
	account, err := h.accounts.CreateServiceAccount(r.Context(), storage.ServiceAccountDraft{OrgID: orgID, Name: body.Name, CreatedBy: user.ID})
	if err != nil {
		writeIAMError(w, err)
		return
	}
	writeJSONStatus(w, http.StatusCreated, account)
}

func (h *IAMHandler) DeleteAccount(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMDeleteServiceAccount)
	if !ok {
		return
	}
	if err := h.accounts.DeleteServiceAccountAs(r.Context(), user.ID, orgID, chi.URLParam(r, paramAccountID)); err != nil {
		writeIAMError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *IAMHandler) DisableAccount(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMUpdateMember)
	if !ok {
		return
	}
	if err := h.accounts.DisableServiceAccount(r.Context(), orgID, chi.URLParam(r, paramAccountID), user.ID, time.Now()); err != nil {
		writeIAMError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *IAMHandler) EnableAccount(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMUpdateMember)
	if !ok {
		return
	}
	if err := h.accounts.EnableServiceAccount(r.Context(), orgID, chi.URLParam(r, paramAccountID), user.ID); err != nil {
		writeIAMError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
