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
