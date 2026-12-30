package handler

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// passwordRenewTimeout bounds what a slow write may add to a sign-in.
const passwordRenewTimeout = 2 * time.Second

// renewPasswordHash replaces a hash written with older parameters, at the one
// moment the password is known. Best effort: the sign-in never fails on it, and
// the next one tries again.
func (h *AuthHandler) renewPasswordHash(ctx context.Context, user *domain.User, password string) {
	if !auth.NeedsRehash(user.PasswordHash) {
		return
	}
	// Only when nobody waits for a turn: a rush must not hash twice per person.
	renewed, idle, err := auth.HashPasswordIfIdle(password)
	if !idle {
		return
	}
	if err != nil {
		log.Printf("WARN: renew password hash for %s: %v", safeLog(user.ID), err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, passwordRenewTimeout)
	defer cancel()
	if err := h.userStore.RenewPasswordHash(ctx, user.ID, user.PasswordHash, renewed); err != nil {
		log.Printf("WARN: renew password hash for %s: %v", safeLog(user.ID), err)
	}
}
