package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

var _ storage.MaintenanceUpdateStore = (*Store)(nil)

const (
	maintenanceOneRunningIndex   = "maintenance_updates_one_running_idx"
	maintenanceOnePerWindowIndex = "maintenance_updates_one_per_window_idx"
	maintenanceUpdateColumns     = `id, project_id, engine, major, from_image, to_image, status, window_start, error, started_at, finished_at`
)

// StartMaintenanceUpdate inserts a RUNNING update; the unique indexes refuse a
// second running one and a second run in the same window occurrence.
func (s *Store) StartMaintenanceUpdate(ctx context.Context, run *domain.MaintenanceUpdate) error {
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO maintenance_updates
		(id, project_id, engine, major, from_image, to_image, status, window_start, started_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'RUNNING', $7, $8)`,
		run.ID, run.ProjectID, run.Engine, run.Major, run.FromImage, run.ToImage, run.Window.UTC(), run.StartedAt)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == uniqueViolation {
		if pqErr.Constraint == maintenanceOnePerWindowIndex {
			return storage.ErrMaintenanceWindowServed
		}
		return storage.ErrMaintenanceUpdateRunning
	}
	if err != nil {
		return fmt.Errorf("record maintenance update: %w", err)
	}
	run.Status = domain.MaintenanceRunning
	return nil
}

// FinishMaintenanceUpdate ends a RUNNING update; false when it was not running.
func (s *Store) FinishMaintenanceUpdate(ctx context.Context, id, status, errText string, at time.Time) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE maintenance_updates SET status = $2, error = $3, finished_at = $4
		WHERE id = $1 AND status = 'RUNNING'`, id, status, errText, at.UTC())
	if err != nil {
		return false, fmt.Errorf("finish maintenance update %s: %w", id, err)
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

// RunningMaintenanceUpdates are every project's unfinished updates, oldest first.
func (s *Store) RunningMaintenanceUpdates(ctx context.Context) ([]domain.MaintenanceUpdate, error) {
	return s.queryMaintenanceUpdates(ctx, `SELECT `+maintenanceUpdateColumns+
		` FROM maintenance_updates WHERE status = 'RUNNING' ORDER BY started_at`)
}

// MaintenanceUpdates are the project's runs, newest first.
func (s *Store) MaintenanceUpdates(ctx context.Context, projectID string, limit int) ([]domain.MaintenanceUpdate, error) {
	return s.queryMaintenanceUpdates(ctx, `SELECT `+maintenanceUpdateColumns+
		` FROM maintenance_updates WHERE project_id = $1 ORDER BY started_at DESC LIMIT $2`, projectID, limit)
}

func (s *Store) queryMaintenanceUpdates(ctx context.Context, query string, args ...any) ([]domain.MaintenanceUpdate, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read maintenance updates: %w", err)
	}
	defer rows.Close()
	runs := []domain.MaintenanceUpdate{}
	for rows.Next() {
		var run domain.MaintenanceUpdate
		var finished *time.Time
		if err := rows.Scan(&run.ID, &run.ProjectID, &run.Engine, &run.Major, &run.FromImage, &run.ToImage,
			&run.Status, &run.Window, &run.Error, &run.StartedAt, &finished); err != nil {
			return nil, fmt.Errorf("scan maintenance update: %w", err)
		}
		run.FinishedAt = finished
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// RecordMaintenanceSkip keeps the reason the project was left alone.
func (s *Store) RecordMaintenanceSkip(ctx context.Context, projectID, reason string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO maintenance_skips (project_id, reason, skipped_at) VALUES ($1, $2, $3)
		ON CONFLICT (project_id) DO UPDATE SET reason = EXCLUDED.reason, skipped_at = EXCLUDED.skipped_at`,
		projectID, reason, at.UTC())
	if err != nil {
		return fmt.Errorf("record maintenance skip: %w", err)
	}
	return nil
}

// ClearMaintenanceSkip forgets the project's skip reason.
func (s *Store) ClearMaintenanceSkip(ctx context.Context, projectID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM maintenance_skips WHERE project_id = $1`, projectID); err != nil {
		return fmt.Errorf("clear maintenance skip: %w", err)
	}
	return nil
}

// MaintenanceSkip is the project's last skip reason, or nil.
func (s *Store) MaintenanceSkip(ctx context.Context, projectID string) (*domain.MaintenanceSkip, error) {
	var skip domain.MaintenanceSkip
	err := s.db.QueryRowContext(ctx, `SELECT reason, skipped_at FROM maintenance_skips WHERE project_id = $1`, projectID).
		Scan(&skip.Reason, &skip.At)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read maintenance skip: %w", err)
	}
	return &skip, nil
}

// RecordMaintenanceChoice keeps that the owner named their own choice.
func (s *Store) RecordMaintenanceChoice(ctx context.Context, projectID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO maintenance_choices (project_id, chosen_at) VALUES ($1, $2)
		ON CONFLICT (project_id) DO UPDATE SET chosen_at = EXCLUDED.chosen_at`, projectID, at.UTC())
	if err != nil {
		return fmt.Errorf("record maintenance choice: %w", err)
	}
	return nil
}

// BackfillMaintenanceDefault moves, once, the databases that read as opted out
// and whose owner never recorded a choice to taking part. The marker row makes
// every later call a no-op.
func (s *Store) BackfillMaintenanceDefault(ctx context.Context) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin maintenance backfill: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	marked, err := tx.ExecContext(ctx, `INSERT INTO maintenance_default_backfill (id) VALUES (1) ON CONFLICT DO NOTHING`)
	if err != nil {
		return 0, fmt.Errorf("mark maintenance backfill: %w", err)
	}
	if first, _ := marked.RowsAffected(); first == 0 {
		return 0, nil
	}
	moved, err := tx.ExecContext(ctx, `UPDATE database_instances SET auto_minor_version_upgrade = TRUE
		WHERE auto_minor_version_upgrade IS NOT TRUE
		AND NOT EXISTS (SELECT 1 FROM maintenance_choices c WHERE c.project_id = database_instances.project_id)`)
	if err != nil {
		return 0, fmt.Errorf("backfill maintenance default: %w", err)
	}
	count, _ := moved.RowsAffected()
	return count, tx.Commit()
}
