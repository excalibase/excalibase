package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Ending an old credential when a token or key is rotated (the grace window, the retirement itself
// and its audit record), and whose credential generation a new one is held at.

// decodeGrace reads an optional JSON body; an empty body means no grace.
func decodeGrace(w http.ResponseWriter, r *http.Request) (time.Duration, bool) {
	var req rotateTokenRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpError(w, backfillBodyInvalid, http.StatusBadRequest)
			return 0, false
		}
	}
	if req.GraceSeconds < 0 || req.GraceSeconds > maxRotationGraceSeconds {
		httpError(w, fmt.Sprintf("graceSeconds must be between 0 and %d", maxRotationGraceSeconds), http.StatusBadRequest)
		return 0, false
	}
	return time.Duration(req.GraceSeconds) * time.Second, true
}

// retireNow ends a credential at once. An access key is marked revoked and its
// row kept, for audit and last_used; a legacy token is deleted as before.
func (h *AuthHandler) retireNow(ctx context.Context, tok *domain.AccessToken) error {
	if keys := h.accessKeyStore(); tok.IsAccessKey() && keys != nil {
		return keys.RevokeAccessKey(ctx, tok.KeyID, time.Now())
	}
	return h.tokenStore.DeleteToken(ctx, tok.TokenHash)
}

// retireToken deletes the old token, or shortens it to the grace window.
// The window never extends an expiry that was already sooner.
func (h *AuthHandler) retireToken(ctx context.Context, old *domain.AccessToken, grace time.Duration) (*time.Time, error) {
	if grace == 0 {
		return nil, h.retireNow(ctx, old)
	}
	until := time.Now().Add(grace)
	if old.ExpiresAt != nil && old.ExpiresAt.Before(until) {
		until = *old.ExpiresAt
	}
	return &until, h.tokenStore.UpdateTokenExpiry(ctx, old.TokenHash, &until)
}

// auditRotation records the rotation best-effort. Only display prefixes are
// written — never a hash or raw secret.
func (h *AuthHandler) auditRotation(r *http.Request, old, fresh *domain.AccessToken, grace time.Duration) {
	h.auditToken(r, auditActionTokenRotate, old, map[string]interface{}{
		"previousPrefix": old.TokenPrefix,
		"newPrefix":      fresh.TokenPrefix,
		"graceSeconds":   int(grace / time.Second),
		"rotatedBy":      auth.GetUser(r.Context()).ID,
	})
}

// stampServiceOwner lets an admin or a managing service token make a credential owned by a
// service account: the store holds the owner's credential generation, and the request carries
// only the caller's. The generation is the one just read, so a reset racing this write still
// refuses it. A human owner is never stamped here: only that person's own request may.
func (h *AuthHandler) stampServiceOwner(ctx context.Context, ownerID string) context.Context {
	if _, ok := credgen.Of(ctx, ownerID); ok {
		return ctx
	}
	if _, ok := credgen.KeyOf(ctx, ownerID); ok || h.userStore == nil {
		return ctx
	}
	owner, err := h.userStore.FindUserByID(ctx, ownerID)
	if err != nil || owner == nil || !owner.IsService() {
		return ctx
	}
	return credgen.With(ctx, owner.ID, owner.CredentialGeneration)
}

// maxShortenSeconds is the longest window a shortened token may keep: the
// rotation job leaves the old tokens of a service identity this long while the
// consumers re-read the Secret.
const maxShortenSeconds = 7200

type shortenTokenResponse struct {
	ExpiresAt *time.Time `json:"expiresAt"`
	Changed   bool       `json:"changed"`
}

type shortenTokenRequest struct {
	ExpiresInSeconds int `json:"expiresInSeconds"`
}

// ShortenToken makes a token end in at most expiresInSeconds (1 to 7200). It is
// the rotation job's "retire later": the old token stays valid through the
// window, so a consumer that has not re-read its file yet is not cut off. It
// only ever ends a token sooner, never later, and never revokes. The same
// callers may do it as may revoke the token.
func (h *AuthHandler) ShortenToken(w http.ResponseWriter, r *http.Request) {
	tok, ok := h.tokenForCaller(w, r)
	if !ok {
		return
	}
	if caller := auth.GetToken(r.Context()); !auth.IsCapabilityToken(caller) {
		if err := restrictToCallerToken(caller, tok.ProjectID, tok.Scopes, tok.PolicyRef); err != nil {
			httpError(w, "a token may not shorten a token broader than itself", err.status)
			return
		}
	}
	var req shortenTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ExpiresInSeconds < 1 || req.ExpiresInSeconds > maxShortenSeconds {
		httpError(w, fmt.Sprintf("expiresInSeconds must be between 1 and %d", maxShortenSeconds), http.StatusBadRequest)
		return
	}
	if tok.IsAccessKey() {
		httpError(w, "an access key is rotated, not shortened", http.StatusBadRequest)
		return
	}
	now := time.Now()
	if auth.TokenExpiredAt(tok, now) {
		httpError(w, "this token has already expired", http.StatusConflict)
		return
	}
	until := now.Add(time.Duration(req.ExpiresInSeconds) * time.Second)
	if tok.ExpiresAt != nil && !tok.ExpiresAt.After(until) {
		writeJSON(w, shortenTokenResponse{ExpiresAt: tok.ExpiresAt})
		return
	}
	if err := h.tokenStore.UpdateTokenExpiry(r.Context(), tok.TokenHash, &until); err != nil {
		httpError(w, "shortening failed", http.StatusInternalServerError)
		return
	}
	h.auditToken(r, auditActionTokenShorten, tok, map[string]interface{}{
		"name": tok.Name, "previousExpiresAt": tok.ExpiresAt, jsonExpiresAt: until, "shortenedBy": auth.GetUser(r.Context()).ID,
	})
	writeJSON(w, shortenTokenResponse{ExpiresAt: &until, Changed: true})
}
