package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var (
	_ storage.RetryAttemptStore = (*Store)(nil)
	_ storage.ProjectAuditStore = (*Store)(nil)
)

// retryAttemptKeep is how long an attempt is kept: far past the window the cap
// counts over, so the table stays small.
const retryAttemptKeep = 24 * time.Hour

// RecordRetryAttempt files an attempt, and drops this project's attempts too old to count.
func (s *Store) RecordRetryAttempt(ctx context.Context, projectID string, at time.Time) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM retry_attempts WHERE project_id = $1 AND attempted_at < $2`, projectID, at.Add(-retryAttemptKeep)); err != nil {
		return fmt.Errorf("prune retry attempts: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO retry_attempts (project_id, attempted_at) VALUES ($1, $2)`, projectID, at); err != nil {
		return fmt.Errorf("record retry attempt: %w", err)
	}
	return nil
}

// RetryAttemptsSince lists the project's attempts at or after since, newest first.
func (s *Store) RetryAttemptsSince(ctx context.Context, projectID string, since time.Time) ([]time.Time, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT attempted_at FROM retry_attempts WHERE project_id = $1 AND attempted_at >= $2 ORDER BY attempted_at DESC`, projectID, since)
	if err != nil {
		return nil, fmt.Errorf("list retry attempts: %w", err)
	}
	defer rows.Close()
	var attempts []time.Time
	for rows.Next() {
		var at time.Time
		if err := rows.Scan(&at); err != nil {
			return nil, fmt.Errorf("scan retry attempt: %w", err)
		}
		attempts = append(attempts, at)
	}
	return attempts, rows.Err()
}

// AppendProjectAudit adds one entry to the project's audit.
func (s *Store) AppendProjectAudit(ctx context.Context, entry storage.ProjectAuditEntry) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO project_audit (project_id, org_id, actor_user_id, action, outcome, detail_kind, at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		entry.ProjectID, entry.OrgID, entry.ActorUserID, entry.Action, entry.Outcome, entry.DetailKind, entry.At); err != nil {
		return fmt.Errorf("append project audit: %w", err)
	}
	return nil
}

// ProjectAudit lists a project's entries, oldest first.
func (s *Store) ProjectAudit(ctx context.Context, projectID string) ([]storage.ProjectAuditEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT project_id, org_id, actor_user_id, action, outcome, detail_kind, at
		 FROM project_audit WHERE project_id = $1 ORDER BY at, id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list project audit: %w", err)
	}
	defer rows.Close()
	var entries []storage.ProjectAuditEntry
	for rows.Next() {
		var entry storage.ProjectAuditEntry
		if err := rows.Scan(&entry.ProjectID, &entry.OrgID, &entry.ActorUserID, &entry.Action, &entry.Outcome, &entry.DetailKind, &entry.At); err != nil {
			return nil, fmt.Errorf("scan project audit: %w", err)
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
