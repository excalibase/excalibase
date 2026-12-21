package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"
)

const errTokenRequired = "token required"

// CheckReset answers whether a reset link can still be used, so Studio can
// say so when the page opens instead of when the form is sent. It only reads:
// the link stays open. The answer is the same shape for a made-up, used and
// expired link, and it holds nothing about an account, so it cannot tell who
// is registered. It is limited per client like the other link routes.
func (h *EmailTokensHandler) CheckReset(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Token == "" {
		httpError(w, errTokenRequired, http.StatusBadRequest)
		return
	}
	valid, err := h.resetLinkOpen(r.Context(), hashToken(body.Token))
	if err != nil {
		// Not "expired": the caller keeps the form and the confirm decides.
		log.Printf("ERROR: reset link check: %v", err)
		httpError(w, "could not check the link", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]bool{"valid": valid})
}

// resetLinkOpen is true for a stored link that is unused, unexpired and still
// belongs to an account: the conditions ConfirmReset refuses on.
func (h *EmailTokensHandler) resetLinkOpen(ctx context.Context, tokenHash string) (bool, error) {
	var userID, expiresStr string
	var consumed sql.NullString
	err := h.db.QueryRowContext(ctx, findPasswordResetSQL, tokenHash).Scan(&userID, &expiresStr, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	expires, parseErr := time.Parse(time.RFC3339, expiresStr)
	if consumed.Valid || parseErr != nil || time.Now().After(expires) {
		return false, nil
	}
	user, err := h.store.FindUserByID(ctx, userID)
	if err != nil {
		return false, err
	}
	return user != nil, nil
}
