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

// SetSSHTunnelSwitch records the switch and reports the state it replaced,
// read in the same statement so the audit trail names what was really there.
func (s *Store) SetSSHTunnelSwitch(ctx context.Context, projectID string, want domain.SSHTunnelSwitch, updatedBy string) (domain.SSHTunnelSwitch, domain.SSHTunnelSwitchState, error) {
	if projectID == "" || updatedBy == "" {
		return domain.SSHTunnelSwitch{}, domain.SSHTunnelSwitchState{}, fmt.Errorf("%w: a project and the account changing it are both required", domain.ErrInvalidSSHTunnelSwitch)
	}
	if err := want.Validate(); err != nil {
		return domain.SSHTunnelSwitch{}, domain.SSHTunnelSwitchState{}, err
	}
	saved := domain.SSHTunnelSwitchState{ProjectID: projectID}
	var previous domain.SSHTunnelSwitch
	var updatedAt time.Time
	err := s.db.QueryRowContext(ctx, `
WITH previous AS (
    SELECT enabled, tunnel_ignores_allow_list FROM project_ssh_tunnel WHERE project_id = $1
)
INSERT INTO project_ssh_tunnel (project_id, enabled, tunnel_ignores_allow_list, updated_by, updated_at)
VALUES ($1, $2, $3, $4, NOW())
ON CONFLICT (project_id) DO UPDATE SET enabled = EXCLUDED.enabled,
    tunnel_ignores_allow_list = EXCLUDED.tunnel_ignores_allow_list, updated_by = EXCLUDED.updated_by, updated_at = NOW()
RETURNING enabled, tunnel_ignores_allow_list, updated_by, updated_at,
    COALESCE((SELECT enabled FROM previous), FALSE), COALESCE((SELECT tunnel_ignores_allow_list FROM previous), FALSE)`,
		projectID, want.Enabled, want.IgnoresAllowList, updatedBy).
		Scan(&saved.Enabled, &saved.IgnoresAllowList, &saved.UpdatedBy, &updatedAt, &previous.Enabled, &previous.IgnoresAllowList)
	if err != nil {
		return domain.SSHTunnelSwitch{}, domain.SSHTunnelSwitchState{}, fmt.Errorf("record SSH tunnel switch: %w", err)
	}
	saved.UpdatedAt = &updatedAt
	return previous, saved, nil
}
