package postgres

import (
	"context"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.PendingSessionEndStore = (*Store)(nil)

// SavePendingSessionEnd records a copy's pending work, merged with the row already there
// in one statement (see storage.MergePendingSessionEnd): roles unite, the later reset's position and cutoff win.
func (s *Store) SavePendingSessionEnd(ctx context.Context, row storage.PendingSessionEnd) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO pending_session_ends AS p (project_id, pod, roles, wal_position, reset_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (project_id, pod) DO UPDATE SET
			roles = ARRAY(SELECT DISTINCT r FROM unnest(p.roles || EXCLUDED.roles) AS r ORDER BY r),
			wal_position = CASE WHEN EXCLUDED.reset_at > p.reset_at THEN EXCLUDED.wal_position ELSE p.wal_position END,
			reset_at = GREATEST(p.reset_at, EXCLUDED.reset_at)`,
		row.ProjectID, row.Pod, pq.Array(row.Roles), row.Position, row.ResetAt.UTC().Truncate(time.Microsecond))
	return err
}

// PendingSessionEnds lists a project's pending copies.
func (s *Store) PendingSessionEnds(ctx context.Context, projectID string) ([]storage.PendingSessionEnd, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT project_id, pod, roles, wal_position, reset_at FROM pending_session_ends WHERE project_id = $1 ORDER BY pod`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storage.PendingSessionEnd
	for rows.Next() {
		var row storage.PendingSessionEnd
		if err := rows.Scan(&row.ProjectID, &row.Pod, pq.Array(&row.Roles), &row.Position, &row.ResetAt); err != nil {
			return nil, err
		}
		row.ResetAt = row.ResetAt.UTC()
		out = append(out, row)
	}
	return out, rows.Err()
}

// ProjectsWithPendingSessionEnds lists the projects that have work waiting.
func (s *Store) ProjectsWithPendingSessionEnds(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT project_id FROM pending_session_ends ORDER BY project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ClearPendingSessionEnd removes a copy's row unless a later reset replaced it.
func (s *Store) ClearPendingSessionEnd(ctx context.Context, projectID, pod string, resetAt time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM pending_session_ends WHERE project_id = $1 AND pod = $2 AND reset_at <= $3`,
		projectID, pod, resetAt.UTC().Truncate(time.Microsecond))
	return err
}
