package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/backfill"
)

const (
	backfillColumns = `id, project_id, dialect, schema_name, table_name, key_column, statement, batch_size, pause_ms,
	status, first_key, last_key, has_last, end_key, rows_done, batches, message, stop_requested, created_by, created_at, updated_at`
)

// BackfillJobs is the platform-database store of batched backfills.
type BackfillJobs struct{ db *sql.DB }

var _ backfill.JobStore = (*BackfillJobs)(nil)

// NewBackfillJobs is the store of backfills in the platform database db.
func NewBackfillJobs(db *sql.DB) *BackfillJobs { return &BackfillJobs{db: db} }

// Create saves a new running job; a live job on the same table refuses it.
func (b *BackfillJobs) Create(ctx context.Context, job backfill.Job) (backfill.Job, error) {
	job.ID = newBackfillID()
	_, err := b.db.ExecContext(ctx, `INSERT INTO backfill_jobs (id, project_id, dialect, schema_name, table_name, key_column,
		statement, batch_size, pause_ms, status, created_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		job.ID, job.ProjectID, dialectName(job.Dialect), job.Plan.Statement.Schema, job.Plan.Statement.Table, job.Plan.Key,
		job.Statement, job.Plan.BatchSize, job.Pause.Milliseconds(), backfill.StatusRunning, job.CreatedBy)
	var violation *pq.Error
	if errors.As(err, &violation) && violation.Code == uniqueViolation {
		return backfill.Job{}, backfill.ErrJobActive
	}
	if err != nil {
		return backfill.Job{}, fmt.Errorf("save backfill: %w", err)
	}
	return b.Get(ctx, job.ProjectID, job.ID)
}

// Get reads one job of a project.
func (b *BackfillJobs) Get(ctx context.Context, projectID, id string) (backfill.Job, error) {
	row := b.db.QueryRowContext(ctx, "SELECT "+backfillColumns+" FROM backfill_jobs WHERE project_id = $1 AND id = $2", projectID, id)
	job, err := scanBackfill(row)
	if errors.Is(err, sql.ErrNoRows) {
		return backfill.Job{}, backfill.ErrJobNotFound
	}
	return job, err
}

// List reads a project's jobs, newest first.
func (b *BackfillJobs) List(ctx context.Context, projectID string) ([]backfill.Job, error) {
	rows, err := b.db.QueryContext(ctx, "SELECT "+backfillColumns+" FROM backfill_jobs WHERE project_id = $1 ORDER BY created_at DESC LIMIT 100", projectID)
	if err != nil {
		return nil, fmt.Errorf("list backfills: %w", err)
	}
	defer rows.Close()
	return scanBackfills(rows)
}

// Save records progress; it is the job owner's heartbeat.
func (b *BackfillJobs) Save(ctx context.Context, id string, p backfill.Progress) error {
	_, err := b.db.ExecContext(ctx, `UPDATE backfill_jobs SET status = $2, first_key = $3, last_key = $4, has_last = $5,
		end_key = $6, rows_done = $7, batches = $8, message = $9, updated_at = now() WHERE id = $1`,
		id, p.Status, p.First, p.Last, p.HasLast, p.End, p.Rows, p.Batches, p.Message)
	if err != nil {
		return fmt.Errorf("save backfill progress: %w", err)
	}
	return nil
}

// RequestStop asks a job of the project to stop; a job that is not live is left alone.
func (b *BackfillJobs) RequestStop(ctx context.Context, projectID, id string) error {
	result, err := b.db.ExecContext(ctx, `UPDATE backfill_jobs SET stop_requested = TRUE WHERE project_id = $1 AND id = $2`, projectID, id)
	if err != nil {
		return fmt.Errorf("stop backfill: %w", err)
	}
	return requireOneRow(result)
}

// RequestStopProject asks every live job of the project to stop.
func (b *BackfillJobs) RequestStopProject(ctx context.Context, projectID string) error {
	_, err := b.db.ExecContext(ctx, `UPDATE backfill_jobs SET stop_requested = TRUE
		WHERE project_id = $1 AND status IN ('running', 'waiting_for_lock')`, projectID)
	if err != nil {
		return fmt.Errorf("stop the project's backfills: %w", err)
	}
	return nil
}

// StopRequested reads the stop flag of a job.
func (b *BackfillJobs) StopRequested(ctx context.Context, id string) (bool, error) {
	var requested bool
	err := b.db.QueryRowContext(ctx, `SELECT stop_requested FROM backfill_jobs WHERE id = $1`, id).Scan(&requested)
	return requested, err
}

// Reopen makes a stopped or failed job running again. A live job on the same
// table makes the unique index refuse it.
func (b *BackfillJobs) Reopen(ctx context.Context, projectID, id string) (backfill.Job, error) {
	row := b.db.QueryRowContext(ctx, `UPDATE backfill_jobs SET status = 'running', stop_requested = FALSE, message = '', updated_at = now()
		WHERE project_id = $1 AND id = $2 AND status IN ('stopped', 'failed') RETURNING `+backfillColumns, projectID, id)
	job, err := scanBackfill(row)
	var violation *pq.Error
	switch {
	case errors.As(err, &violation) && violation.Code == uniqueViolation:
		return backfill.Job{}, backfill.ErrJobActive
	case errors.Is(err, sql.ErrNoRows):
		if _, getErr := b.Get(ctx, projectID, id); getErr != nil {
			return backfill.Job{}, getErr
		}
		return backfill.Job{}, backfill.ErrNotResumable
	}
	return job, err
}

// ClaimStale takes the live jobs nobody has saved for olderThan, touching
// them so another process does not take them too.
func (b *BackfillJobs) ClaimStale(ctx context.Context, olderThan time.Duration) ([]backfill.Job, error) {
	rows, err := b.db.QueryContext(ctx, `UPDATE backfill_jobs SET updated_at = now()
		WHERE id IN (SELECT id FROM backfill_jobs WHERE status IN ('running', 'waiting_for_lock')
			AND updated_at < now() - make_interval(secs => $1) FOR UPDATE SKIP LOCKED)
		RETURNING `+backfillColumns, olderThan.Seconds())
	if err != nil {
		return nil, fmt.Errorf("claim backfills: %w", err)
	}
	defer rows.Close()
	return scanBackfills(rows)
}

func requireOneRow(result sql.Result) error {
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return backfill.ErrJobNotFound
	}
	return nil
}

const dialectPostgres = "postgres"

func dialectName(d backfill.Dialect) string {
	if d == backfill.MySQL {
		return "mysql"
	}
	return dialectPostgres
}

func newBackfillID() string {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	return "bf-" + hex.EncodeToString(raw)
}

func scanBackfills(rows *sql.Rows) ([]backfill.Job, error) {
	var jobs []backfill.Job
	for rows.Next() {
		job, err := scanBackfill(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func scanBackfill(row rowScanner) (backfill.Job, error) {
	var job backfill.Job
	var dialect string
	var pauseMillis int64
	p := &job.Progress
	err := row.Scan(&job.ID, &job.ProjectID, &dialect, &job.Plan.Statement.Schema, &job.Plan.Statement.Table, &job.Plan.Key,
		&job.Statement, &job.Plan.BatchSize, &pauseMillis, &p.Status, &p.First, &p.Last, &p.HasLast, &p.End, &p.Rows,
		&p.Batches, &p.Message, &job.StopRequested, &job.CreatedBy, &job.CreatedAt, &job.UpdatedAt)
	if err != nil {
		return backfill.Job{}, err
	}
	if dialect == "mysql" {
		job.Dialect = backfill.MySQL
	}
	job.Plan.Dialect = job.Dialect
	if err := job.Restore(); err != nil {
		return backfill.Job{}, fmt.Errorf("backfill %s: %w", job.ID, err)
	}
	job.Pause = time.Duration(pauseMillis) * time.Millisecond
	return job, nil
}
