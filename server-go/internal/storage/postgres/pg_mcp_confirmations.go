package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// mcpConfirmLockSpace is the one lock every Put takes: the store's total cap
// and each user's are both counts over the table, so two replicas must not
// count and insert at once.
const mcpConfirmLockSpace = 914

const lockConfirmationsSQL = `SELECT pg_advisory_xact_lock($1::int, 914)`

var _ storage.MCPConfirmStore = (*Store)(nil)

// PutMCPConfirmation stores a confirmation token, after dropping the expired ones.
func (s *Store) PutMCPConfirmation(ctx context.Context, token storage.MCPConfirmation, now time.Time, maxPerUser, maxTotal int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin mcp confirmation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, lockConfirmationsSQL, mcpConfirmLockSpace); err != nil {
		return fmt.Errorf("lock mcp confirmations: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_confirmations WHERE expires_at <= $1`, now); err != nil {
		return fmt.Errorf("prune mcp confirmations: %w", err)
	}
	var user, total int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FILTER (WHERE user_id = $1), count(*) FROM mcp_confirmations`, token.UserID).Scan(&user, &total); err != nil {
		return fmt.Errorf("count mcp confirmations: %w", err)
	}
	if user >= maxPerUser {
		return storage.ErrMCPConfirmUserFull
	}
	if total >= maxTotal {
		return storage.ErrMCPConfirmStoreFull
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO mcp_confirmations (token_hash, user_id, session, tool, project_id, target_id, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		token.TokenHash, token.UserID, token.Session, token.Tool, token.Project, token.TargetID, token.Expires); err != nil {
		return fmt.Errorf("keep mcp confirmation: %w", err)
	}
	return tx.Commit()
}

// TakeMCPConfirmation spends a token: one statement deletes it and returns it, so two takers
// of one token never both get it.
func (s *Store) TakeMCPConfirmation(ctx context.Context, tokenHash []byte, userID, session string) (storage.MCPConfirmation, bool, error) {
	token := storage.MCPConfirmation{TokenHash: tokenHash, UserID: userID, Session: session}
	err := s.db.QueryRowContext(ctx,
		`DELETE FROM mcp_confirmations WHERE token_hash = $1 AND user_id = $2 AND session = $3
		 RETURNING tool, project_id, target_id, expires_at`, tokenHash, userID, session).
		Scan(&token.Tool, &token.Project, &token.TargetID, &token.Expires)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.MCPConfirmation{}, false, nil
	}
	if err != nil {
		return storage.MCPConfirmation{}, false, fmt.Errorf("take mcp confirmation: %w", err)
	}
	return token, true, nil
}
