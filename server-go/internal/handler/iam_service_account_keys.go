package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	defaultKeyDays = 90
	errKeyBody     = "send an optional name and expiresInDays from 1 to 365"
)

// createdKey is the one answer that carries a key's secret: it is shown here and never again.
type createdKey struct {
	*domain.ServiceAccountKey
	Secret string `json:"secret"`
}

type keyBody struct {
	Name          string `json:"name"`
	ExpiresInDays int    `json:"expiresInDays"`
}

func (h *IAMHandler) ListAccountKeys(w http.ResponseWriter, r *http.Request) {
	_, orgID, ok := h.caller(w, r, authz.IAMListServiceAccounts)
	if !ok {
		return
	}
	accountID := chi.URLParam(r, paramAccountID)
	if _, err := h.findAccount(r, orgID); err != nil {
		writeIAMError(w, err)
		return
	}
	keys, err := h.accounts.ListServiceAccountKeys(r.Context(), orgID, accountID)
	if err != nil {
		writeIAMError(w, err)
		return
	}
	writeJSON(w, map[string]any{"keys": keys})
}

// CreateAccountKey mints a key. The secret is in this answer only: the store keeps its digest.
func (h *IAMHandler) CreateAccountKey(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMCreateServiceAccountKey)
	if !ok {
		return
	}
	body, err := readKeyBody(w, r)
	if err != nil {
		httpError(w, errKeyBody, http.StatusBadRequest)
		return
	}
	minted, err := auth.GenerateServiceAccountKey()
	if err != nil {
		writeIAMError(w, err)
		return
	}
	stored, err := h.accounts.CreateServiceAccountKeyAs(r.Context(), user.ID, storage.ServiceAccountKeyDraft{
		OrgID: orgID, ServiceAccountID: chi.URLParam(r, paramAccountID), Name: body.Name, KeyID: minted.KeyID,
		SecretHash: auth.HashAccessKeySecret(minted.Secret), CreatedBy: user.ID,
		ExpiresAt: time.Now().Add(time.Duration(body.ExpiresInDays) * 24 * time.Hour),
	})
	if err != nil {
		writeIAMError(w, err)
		return
	}
	w.Header().Set(cacheControlHeader, cacheNoStore)
	writeJSONStatus(w, http.StatusCreated, createdKey{ServiceAccountKey: stored, Secret: minted.Raw})
}

func readKeyBody(w http.ResponseWriter, r *http.Request) (keyBody, error) {
	body := keyBody{ExpiresInDays: defaultKeyDays}
	if r.ContentLength == 0 {
		return body, nil
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.ExpiresInDays < 1 || body.ExpiresInDays > 365 || len(body.Name) > 128 {
		return body, errors.New(errKeyBody)
	}
	return body, nil
}

func (h *IAMHandler) RevokeAccountKey(w http.ResponseWriter, r *http.Request) {
	user, orgID, ok := h.caller(w, r, authz.IAMRevokeServiceAccountKey)
	if !ok {
		return
	}
	err := h.accounts.RevokeServiceAccountKeyAs(r.Context(), user.ID, orgID, chi.URLParam(r, paramAccountID), chi.URLParam(r, paramKeyID), time.Now())
	if err != nil {
		writeIAMError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
