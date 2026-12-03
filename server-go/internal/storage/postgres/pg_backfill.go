package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/backfill"
)

const (
	backfillColumns = `id, project_id, dialect, schema_name, table_name, key_column, statement, batch_size, pause_ms,
	status, first_key, last_key, has_last, end_key, rows_done, batches, message, stop_requested, created_by, created_at, updated_at, run_generation`
)

const reopenSQL = `UPDATE backfill_jobs SET status = 'running', stop_requested = FALSE, message = '', updated_at = now(),
	run_generation = run_generation + 1
	WHERE project_id = $1 AND id = $2 AND status IN ('stopped', 'failed') RETURNING ` + backfillColumns

const claimStaleSQL = `UPDATE backfill_jobs SET updated_at = now(), run_generation = run_generation + 1
	WHERE id IN (SELECT id FROM backfill_jobs WHERE status IN ('running', 'waiting_for_lock')
		AND updated_at < now() - make_interval(secs => $1) FOR UPDATE SKIP LOCKED)
	RETURNING ` + backfillColumns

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
	jobs, unreadable, err := scanBackfills(rows, flagUnreadable)
	rows.Close()
	b.markFailed(ctx, unreadable)
	return jobs, err
}

// Save records progress; it is the job owner's heartbeat. Only the runner
// that holds the job's current generation may save.
func (b *BackfillJobs) Save(ctx context.Context, id string, generation int64, p backfill.Progress) error {
	result, err := b.db.ExecContext(ctx, `UPDATE backfill_jobs SET status = $2, first_key = $3, last_key = $4, has_last = $5,
		end_key = $6, rows_done = $7, batches = $8, message = $9, updated_at = now() WHERE id = $1 AND run_generation = $10`,
		id, p.Status, p.First, p.Last, p.HasLast, p.End, p.Rows, p.Batches, p.Message, generation)
	if err != nil {
		return fmt.Errorf("save backfill progress: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return backfill.ErrSuperseded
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

// Reopen makes a stopped or failed job running again under a new generation.
// A live job on the same table makes the unique index refuse it, and a job
// whose statement is no longer accepted stays as it was.
func (b *BackfillJobs) Reopen(ctx context.Context, projectID, id string) (backfill.Job, error) {
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return backfill.Job{}, fmt.Errorf("resume backfill: %w", err)
	}
	defer tx.Rollback()
	row := tx.QueryRowContext(ctx, reopenSQL, projectID, id) // NOSONAR: a constant statement, the values are bound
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
	case errors.Is(err, backfill.ErrStatementRefused):
		return backfill.Job{}, backfill.ErrStatementRefused
	case err != nil:
		return backfill.Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return backfill.Job{}, fmt.Errorf("resume backfill: %w", err)
	}
	return job, nil
}

// ClaimStale takes the live jobs nobody has saved for olderThan, touching
// them so another process does not take them too, and gives each a new
// generation so a runner that is merely slow can no longer save.
func (b *BackfillJobs) ClaimStale(ctx context.Context, olderThan time.Duration) ([]backfill.Job, error) {
	rows, err := b.db.QueryContext(ctx, claimStaleSQL, olderThan.Seconds()) // NOSONAR: a constant statement, the value is bound
	if err != nil {
		return nil, fmt.Errorf("claim backfills: %w", err)
	}
	jobs, unreadable, scanErr := scanBackfills(rows, dropUnreadable)
	rows.Close()
	b.markFailed(ctx, unreadable)
	return jobs, scanErr
}

// markFailed ends live jobs whose statement is no longer accepted, so they
// stop holding their tables.
func (b *BackfillJobs) markFailed(ctx context.Context, ids []string) {
	for _, id := range ids {
		if _, err := b.db.ExecContext(ctx, `UPDATE backfill_jobs SET status = 'failed', message = $2, run_generation = run_generation + 1
			WHERE id = $1 AND status IN ('running', 'waiting_for_lock')`, id, backfill.ErrStatementRefused.Error()); err != nil {
			log.Printf("backfill %s: could not mark it failed: %v", id, err)
		}
	}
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

// unreadablePolicy says what a listing does with a job it cannot read back.
type unreadablePolicy int

const (
	flagUnreadable unreadablePolicy = iota // keep it, marked failed
	dropUnreadable                         // leave it out
)

// scanBackfills reads every row. A job whose statement the parser now refuses
// does not fail the rest: it is flagged as failed, or dropped, per policy.
func scanBackfills(rows *sql.Rows, policy unreadablePolicy) ([]backfill.Job, []string, error) {
	var jobs []backfill.Job
	var unreadable []string
	for rows.Next() {
		job, err := scanBackfill(rows)
		switch {
		case errors.Is(err, backfill.ErrStatementRefused):
			log.Printf("backfill %s: %v", job.ID, err)
			unreadable = append(unreadable, job.ID)
			if policy == flagUnreadable {
				job.Progress.Status, job.Progress.Message = backfill.StatusFailed, backfill.ErrStatementRefused.Error()
				jobs = append(jobs, job)
			}
		case err != nil:
			return nil, nil, err
		default:
			jobs = append(jobs, job)
		}
	}
	return jobs, unreadable, rows.Err()
}

func scanBackfill(row rowScanner) (backfill.Job, error) {
	var job backfill.Job
	var dialect string
	var pauseMillis int64
	p := &job.Progress
	err := row.Scan(&job.ID, &job.ProjectID, &dialect, &job.Plan.Statement.Schema, &job.Plan.Statement.Table, &job.Plan.Key,
		&job.Statement, &job.Plan.BatchSize, &pauseMillis, &p.Status, &p.First, &p.Last, &p.HasLast, &p.End, &p.Rows,
		&p.Batches, &p.Message, &job.StopRequested, &job.CreatedBy, &job.CreatedAt, &job.UpdatedAt, &job.Generation)
	if err != nil {
		return backfill.Job{}, err
	}
	if dialect == "mysql" {
		job.Dialect = backfill.MySQL
	}
	job.Plan.Dialect = job.Dialect
	job.Pause = time.Duration(pauseMillis) * time.Millisecond
	if err := job.Restore(); err != nil {
		return job, fmt.Errorf("backfill %s: %w: %v", job.ID, backfill.ErrStatementRefused, err)
	}
	return job, nil
}
