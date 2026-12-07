package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.SSHTunnelSwitchStore = (*Store)(nil)

// GetSSHTunnelSwitch returns the project's SSH tunnel switch (EXC-966).
func (s *Store) GetSSHTunnelSwitch(ctx context.Context, projectID string) (domain.SSHTunnelSwitchState, error) {
	state := domain.SSHTunnelSwitchState{ProjectID: projectID}
	var updatedAt time.Time
	err := s.db.QueryRowContext(ctx,
		`SELECT enabled, tunnel_ignores_allow_list, updated_by, updated_at FROM project_ssh_tunnel WHERE project_id = $1`, projectID).
		Scan(&state.Enabled, &state.IgnoresAllowList, &state.UpdatedBy, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return domain.SSHTunnelSwitchState{}, fmt.Errorf("read SSH tunnel switch: %w", err)
	}
	state.UpdatedAt = &updatedAt
	return state, nil
}

// SetSSHTunnelSwitch records the switch and reports the state it replaced.
// The row is made if absent and locked before it is changed, so a second
// writer waits for the first and the audit trail names what was really there.
func (s *Store) SetSSHTunnelSwitch(ctx context.Context, projectID string, want domain.SSHTunnelSwitch, updatedBy string) (domain.SSHTunnelSwitch, domain.SSHTunnelSwitchState, error) {
	none := domain.SSHTunnelSwitchState{}
	if projectID == "" || updatedBy == "" {
		return domain.SSHTunnelSwitch{}, none, fmt.Errorf("%w: a project and the account changing it are both required", domain.ErrInvalidSSHTunnelSwitch)
	}
	if err := want.Validate(); err != nil {
		return domain.SSHTunnelSwitch{}, none, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SSHTunnelSwitch{}, none, fmt.Errorf("begin SSH tunnel switch change: %w", err)
	}
	defer tx.Rollback()
	previous, err := lockSSHTunnelSwitch(ctx, tx, projectID)
	if err != nil {
		return domain.SSHTunnelSwitch{}, none, err
	}
	saved := domain.SSHTunnelSwitchState{ProjectID: projectID}
	var updatedAt time.Time
	err = tx.QueryRowContext(ctx, `
UPDATE project_ssh_tunnel SET enabled = $2, tunnel_ignores_allow_list = $3, updated_by = $4, updated_at = NOW()
WHERE project_id = $1
RETURNING enabled, tunnel_ignores_allow_list, updated_by, updated_at`, projectID, want.Enabled, want.IgnoresAllowList, updatedBy).
		Scan(&saved.Enabled, &saved.IgnoresAllowList, &saved.UpdatedBy, &updatedAt)
	if err != nil {
		return domain.SSHTunnelSwitch{}, none, fmt.Errorf("record SSH tunnel switch: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.SSHTunnelSwitch{}, none, fmt.Errorf("commit SSH tunnel switch: %w", err)
	}
	saved.UpdatedAt = &updatedAt
	return previous, saved, nil
}

// lockSSHTunnelSwitch makes the project's row if it has none (off, as a
// missing row reads), then locks it and returns what it holds.
func lockSSHTunnelSwitch(ctx context.Context, tx *sql.Tx, projectID string) (domain.SSHTunnelSwitch, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_ssh_tunnel (project_id) VALUES ($1) ON CONFLICT (project_id) DO NOTHING`, projectID); err != nil {
		return domain.SSHTunnelSwitch{}, fmt.Errorf("make SSH tunnel switch row: %w", err)
	}
	var previous domain.SSHTunnelSwitch
	err := tx.QueryRowContext(ctx,
		`SELECT enabled, tunnel_ignores_allow_list FROM project_ssh_tunnel WHERE project_id = $1 FOR UPDATE`, projectID).
		Scan(&previous.Enabled, &previous.IgnoresAllowList)
	if err != nil {
		return domain.SSHTunnelSwitch{}, fmt.Errorf("lock SSH tunnel switch: %w", err)
	}
	return previous, nil
}
