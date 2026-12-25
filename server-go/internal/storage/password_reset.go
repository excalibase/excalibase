package storage

import (
	"context"
	"errors"
	"time"
)

// ErrResetLinkSpent is a reset link that another request used first.
var ErrResetLinkSpent = errors.New("the reset link is already used")

// PasswordResetByLink is one confirmed reset: the link, the account it was
// mailed for and the hash of the new password.
type PasswordResetByLink struct {
	TokenHash, UserID, PasswordHash string
	Now                             time.Time
}

// PasswordResetStore makes a confirmed reset.
type PasswordResetStore interface {
	// ResetPasswordByLink spends a reset link, sets the password and ends every
	// session and access token, all or none; ErrResetLinkSpent for a link
	// already used. It returns how many access tokens were revoked.
	ResetPasswordByLink(ctx context.Context, reset PasswordResetByLink) (int, error)
}
