package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.DBBanStore = (*Store)(nil)

func scanDBBan(row interface{ Scan(...any) error }) (domain.DBEndpointBan, error) {
	var ban domain.DBEndpointBan
	var reason, origin string
	err := row.Scan(&ban.ProjectID, &ban.CIDR, &reason, &origin, &ban.Note, &ban.CreatedBy, &ban.CreatedAt, &ban.ExpiresAt, &ban.Hits)
	ban.Reason, ban.Origin = domain.DBBanReason(reason), domain.DBBanOrigin(origin)
	return ban, err
}

// ListDBBans returns the project's bans still in force at now.
func (s *Store) ListDBBans(ctx context.Context, projectID string, now time.Time) ([]domain.DBEndpointBan, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT project_id, cidr, reason, origin, note, created_by, created_at, expires_at, hits FROM database_endpoint_bans WHERE project_id = $1 AND expires_at > $2 ORDER BY created_at, cidr`, projectID, now)
	if err != nil {
		return nil, fmt.Errorf("list blocked addresses: %w", err)
	}
	defer rows.Close()
	var bans []domain.DBEndpointBan
	for rows.Next() {
		ban, err := scanDBBan(rows)
		if err != nil {
			return nil, fmt.Errorf("read blocked address: %w", err)
		}
		bans = append(bans, ban)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list blocked addresses: %w", err)
	}
	return bans, nil
}

// SaveDBBan records a ban, keeping the hit count of one it replaces.
func (s *Store) SaveDBBan(ctx context.Context, ban domain.DBEndpointBan) (domain.DBEndpointBan, error) {
	saved, err := scanDBBan(s.db.QueryRowContext(ctx, `
INSERT INTO database_endpoint_bans (project_id, cidr, reason, origin, note, created_by, created_at, expires_at, hits)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (project_id, cidr) DO UPDATE SET reason = EXCLUDED.reason, origin = EXCLUDED.origin, note = EXCLUDED.note,
    created_by = EXCLUDED.created_by, created_at = EXCLUDED.created_at, expires_at = EXCLUDED.expires_at
RETURNING project_id, cidr, reason, origin, note, created_by, created_at, expires_at, hits`,
		ban.ProjectID, ban.CIDR, string(ban.Reason), string(ban.Origin), ban.Note, ban.CreatedBy, ban.CreatedAt, ban.ExpiresAt, ban.Hits))
	if err != nil {
		return domain.DBEndpointBan{}, fmt.Errorf("record blocked address: %w", err)
	}
	return saved, nil
}

// DeleteDBBan lifts one ban.
func (s *Store) DeleteDBBan(ctx context.Context, projectID, cidr string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM database_endpoint_bans WHERE project_id = $1 AND cidr = $2`, projectID, cidr)
	if err != nil {
		return false, fmt.Errorf("lift blocked address: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("lift blocked address: %w", err)
	}
	return removed > 0, nil
}

// DeleteExpiredDBBans drops the project's lapsed bans.
func (s *Store) DeleteExpiredDBBans(ctx context.Context, projectID string, now time.Time) (int, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM database_endpoint_bans WHERE project_id = $1 AND expires_at <= $2`, projectID, now)
	if err != nil {
		return 0, fmt.Errorf("drop lapsed blocked addresses: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("drop lapsed blocked addresses: %w", err)
	}
	return int(removed), nil
}

// ProjectsWithExpiredDBBans names the projects holding a lapsed ban.
func (s *Store) ProjectsWithExpiredDBBans(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT project_id FROM database_endpoint_bans WHERE expires_at <= $1 ORDER BY project_id`, now)
	if err != nil {
		return nil, fmt.Errorf("find lapsed blocked addresses: %w", err)
	}
	defer rows.Close()
	var projects []string
	for rows.Next() {
		var projectID string
		if err := rows.Scan(&projectID); err != nil {
			return nil, fmt.Errorf("find lapsed blocked addresses: %w", err)
		}
		projects = append(projects, projectID)
	}
	return projects, rows.Err()
}

// DeleteDBBans forgets every ban of a project.
func (s *Store) DeleteDBBans(ctx context.Context, projectID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM database_endpoint_bans WHERE project_id = $1`, projectID); err != nil {
		return fmt.Errorf("delete blocked addresses: %w", err)
	}
	return nil
}
