package storage

import (
	"context"
	"errors"
	"time"
)

// ErrMCPConfirmUserFull is a caller who already holds as many live
// confirmation tokens as one account may.
var ErrMCPConfirmUserFull = errors.New("the user holds too many confirmations")

// ErrMCPConfirmStoreFull is a store with as many live tokens as it may hold.
var ErrMCPConfirmStoreFull = errors.New("too many confirmations are waiting")

// MCPConfirmation is what one issued confirmation token is good for. Only the
// token's hash is kept.
type MCPConfirmation struct {
	TokenHash []byte
	UserID    string
	Session   string
	Tool      string
	Project   string
	TargetID  string
	Expires   time.Time
}

// MCPConfirmStore keeps the destructive MCP tools' confirmation tokens where
// every replica sees them (EXC-914), so a token minted on one is redeemed on
// another, once.
type MCPConfirmStore interface {
	// PutMCPConfirmation stores the token after dropping those expired at now. It refuses with
	// ErrMCPConfirmUserFull or ErrMCPConfirmStoreFull when the caller or the
	// store already holds maxPerUser or maxTotal live tokens.
	PutMCPConfirmation(ctx context.Context, token MCPConfirmation, now time.Time, maxPerUser, maxTotal int) error
	// TakeMCPConfirmation removes the token and returns it, only when the hash, user and
	// session all match; a token that does not match is left for its owner.
	// Two takers of one token never both get it.
	TakeMCPConfirmation(ctx context.Context, tokenHash []byte, userID, session string) (MCPConfirmation, bool, error)
}
