package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const sweepErrorFormat = "%w: %v"

var (
	// ErrSessionsNotEnded is a sweep that left a session of the account alive.
	ErrSessionsNotEnded = errors.New("sessions not ended")
	// ErrAccessTokensNotEnded is a sweep that ended the sessions but left an access token alive.
	ErrAccessTokensNotEnded = errors.New("access tokens not revoked")
)

// CredentialTokens is the slice of the token store a sweep needs.
type CredentialTokens interface {
	ListTokensByUser(ctx context.Context, userID string) ([]*domain.AccessToken, error)
	DeleteToken(ctx context.Context, tokenHash string) error
}

// CredentialSweep says what a sweep spares: Keep is a token hash left alive
// (the caller's own session), and access tokens go only when AccessKeys is set.
type CredentialSweep struct {
	Keep       string
	AccessKeys bool
}

// EndCredentials ends every session of the account but sweep.Keep, then, when
// asked, revokes its access tokens, and returns how many access tokens went.
// Sessions go first, so a failure part way leaves the stronger half done.
func EndCredentials(ctx context.Context, store CredentialTokens, userID string, sweep CredentialSweep) (int, error) {
	tokens, err := store.ListTokensByUser(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf(sweepErrorFormat, ErrSessionsNotEnded, err)
	}
	var accessTokens []*domain.AccessToken
	for _, token := range tokens {
		if token.TokenHash == sweep.Keep {
			continue
		}
		if !IsSessionToken(token) {
			accessTokens = append(accessTokens, token)
			continue
		}
		if err := store.DeleteToken(ctx, token.TokenHash); err != nil {
			return 0, fmt.Errorf(sweepErrorFormat, ErrSessionsNotEnded, err)
		}
	}
	if !sweep.AccessKeys {
		return 0, nil
	}
	for i, token := range accessTokens {
		if err := store.DeleteToken(ctx, token.TokenHash); err != nil {
			return i, fmt.Errorf(sweepErrorFormat, ErrAccessTokensNotEnded, err)
		}
	}
	return len(accessTokens), nil
}
