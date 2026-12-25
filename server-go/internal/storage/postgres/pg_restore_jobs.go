package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type RestoreJobsStore struct{ s *Store }

func NewRestoreJobs(s *Store) *RestoreJobsStore { return &RestoreJobsStore{s: s} }

// RestoreJobs on *Store satisfies storage.PlatformStore.RestoreJobs.
func (s *Store) RestoreJobs() storage.RestoreJobStore { return NewRestoreJobs(s) }

// restoreJobStartLockSpace serialises the start of restores per source
// project, so a duplicate submitted at the same moment sees the first one.
const restoreJobStartLockSpace = 568

const upsertRestoreJobSQL = `
		INSERT INTO restore_jobs (id, source_project_id, new_project_id, new_project_name, mode, status, current_step, target_kind, target_value, failure_reason, owner, heartbeat_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NOW(), NOW())
		ON CONFLICT (id) DO UPDATE SET
			status = EXCLUDED.status,
			current_step = EXCLUDED.current_step,
			failure_reason = EXCLUDED.failure_reason,
			owner = EXCLUDED.owner,
			heartbeat_at = NOW(),
			updated_at = NOW()`

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func upsertRestoreJob(ctx context.Context, db execer, j *domain.RestoreJob) error {
	mode := j.Mode
	if mode == "" {
		mode = domain.RestoreModeNewProject
	}
	_, err := db.ExecContext(ctx, upsertRestoreJobSQL,
		j.ID, j.SourceProjectID, j.NewProjectID, j.NewProjectName, mode, j.Status, j.CurrentStep,
		j.TargetKind, j.TargetValue, j.FailureReason, j.Owner)
	return err
}

func (r *RestoreJobsStore) UpsertRestoreJob(ctx context.Context, j *domain.RestoreJob) error {
	return upsertRestoreJob(ctx, r.s.db, j)
}

// StartRestoreJob records a new running job unless one already running
// conflicts with it. See storage.RestoreJobStore.
func (r *RestoreJobsStore) StartRestoreJob(ctx context.Context, j *domain.RestoreJob, slot storage.ProjectSlot) error {
	tx, err := r.s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin restore job start: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		restoreJobStartLockSpace, j.SourceProjectID); err != nil {
		return fmt.Errorf("lock restore jobs of %s: %w", j.SourceProjectID, err)
	}
	running, err := queryRestoreJobs(ctx, tx, restoreJobColumns+` WHERE status = 'RUNNING' AND source_project_id = $1`, j.SourceProjectID)
	if err != nil {
		return err
	}
	for i := range running {
		if storage.RestoreJobsConflict(&running[i], j) {
			return storage.ErrRestoreAlreadyRunning
		}
	}
	if err := admitRestoreSlot(ctx, tx, slot); err != nil {
		return err
	}
	if err := upsertRestoreJob(ctx, tx, j); err != nil {
		return fmt.Errorf("insert restore job %s: %w", j.ID, err)
	}
	if slot.OrgID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE restore_jobs SET org_id = $2 WHERE id = $1`, j.ID, slot.OrgID); err != nil {
			return fmt.Errorf("record the slot of restore job %s: %w", j.ID, err)
		}
	}
	return tx.Commit()
}

// admitRestoreSlot refuses a restore into a new project when its organisation
// has no free slot. It takes the lock project creation takes, so the job and
// a create racing it for the last slot are serialized; once inserted, the
// running job is counted as holding that slot.
func admitRestoreSlot(ctx context.Context, tx *sql.Tx, slot storage.ProjectSlot) error {
	if slot.MaxProjects <= 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`,
		orgProjectLimitLockSpace, slot.OrgID); err != nil {
		return fmt.Errorf("lock org project slots: %w", err)
	}
	held, err := countOrgProjectSlots(tx, slot.OrgID, "")
	if err != nil {
		return err
	}
	return storage.CheckOrgProjectSlot(held, slot.MaxProjects)
}

// UpdateRunningRestoreJob is the only write a driver makes after Start. The
// WHERE clause is the whole point: RUNNING and owner pin the write to a job
// this process still holds, so a driver whose job was swept away cannot
// resurrect it, and a terminal outcome can never be written over.
func (r *RestoreJobsStore) UpdateRunningRestoreJob(ctx context.Context, j *domain.RestoreJob, owner string) (bool, error) {
	res, err := r.s.db.ExecContext(ctx, `
		UPDATE restore_jobs
		SET status = $1, current_step = $2, failure_reason = $3, heartbeat_at = NOW(), updated_at = NOW()
		WHERE id = $4 AND status = 'RUNNING' AND owner = $5`,
		j.Status, j.CurrentStep, j.FailureReason, j.ID, owner)
	if err != nil {
		return false, fmt.Errorf("update restore job %s: %w", j.ID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update restore job %s: %w", j.ID, err)
	}
	return affected == 1, nil
}

// HeartbeatRestoreJob proves the owner is still alive. It reports false once
// the job is no longer ours, which is how a driver learns it was swept.
func (r *RestoreJobsStore) HeartbeatRestoreJob(ctx context.Context, id, owner string) (bool, error) {
	res, err := r.s.db.ExecContext(ctx, `
		UPDATE restore_jobs SET heartbeat_at = NOW()
		WHERE id = $1 AND status = 'RUNNING' AND owner = $2`, id, owner)
	if err != nil {
		return false, fmt.Errorf("heartbeat restore job %s: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("heartbeat restore job %s: %w", id, err)
	}
	return affected == 1, nil
}

// FailAbandonedRestoreJobs fails running jobs whose owner has gone quiet.
// Jobs this process owns are excluded — it knows it is alive — and so is
// every job whose heartbeat is still fresh, which is what keeps a rolling
// deploy from failing the restores its peers are driving.
func (r *RestoreJobsStore) FailAbandonedRestoreJobs(ctx context.Context, owner string, staleAfter time.Duration, reason string) ([]domain.RestoreJob, error) {
	rows, err := r.s.db.QueryContext(ctx, `
		UPDATE restore_jobs
		SET status = 'FAILED', failure_reason = $1, updated_at = NOW()
		WHERE status = 'RUNNING' AND owner <> $2 AND heartbeat_at < NOW() - $3::interval
		RETURNING id, source_project_id, new_project_id, mode`,
		reason, owner, fmt.Sprintf("%d milliseconds", staleAfter.Milliseconds()))
	if err != nil {
		return nil, fmt.Errorf("fail abandoned restore jobs: %w", err)
	}
	defer rows.Close()

	failed := []domain.RestoreJob{}
	for rows.Next() {
		var j domain.RestoreJob
		if err := rows.Scan(&j.ID, &j.SourceProjectID, &j.NewProjectID, &j.Mode); err != nil {
			return nil, fmt.Errorf("fail abandoned restore jobs: %w", err)
		}
		j.Status = domain.RestoreStatusFailed
		j.FailureReason = reason
		failed = append(failed, j)
	}
	return failed, rows.Err()
}

var _ storage.AbandonedRestoreJobs = (*RestoreJobsStore)(nil)

func staleInterval(staleAfter time.Duration) string {
	return fmt.Sprintf("%d milliseconds", staleAfter.Milliseconds())
}

// FindAbandonedRestoreJobs lists the jobs FailAbandonedRestoreJobs would fail, without failing them.
func (r *RestoreJobsStore) FindAbandonedRestoreJobs(ctx context.Context, owner string, staleAfter time.Duration) ([]domain.RestoreJob, error) {
	return queryRestoreJobs(ctx, r.s.db, restoreJobColumns+` WHERE status = 'RUNNING' AND owner <> $1 AND heartbeat_at < NOW() - $2::interval ORDER BY created_at`,
		owner, staleInterval(staleAfter))
}

// FenceRestoreJob takes a job from its owner. See storage.AbandonedRestoreJobs. The heartbeat is compared as
// the exact value the look read, so an owner that beat in between keeps its job.
func (r *RestoreJobsStore) FenceRestoreJob(ctx context.Context, id, owner, heartbeat, fencedBy string) (bool, error) {
	res, err := r.s.db.ExecContext(ctx, `
		UPDATE restore_jobs
		SET owner = $4, heartbeat_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND status = 'RUNNING' AND owner = $2 AND heartbeat_at = $3::timestamptz`,
		id, owner, heartbeat, fencedBy)
	if err != nil {
		return false, fmt.Errorf("fence restore job: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SettleFencedRestoreJob ends a job the caller fenced. See storage.AbandonedRestoreJobs.
func (r *RestoreJobsStore) SettleFencedRestoreJob(ctx context.Context, id, fencedBy, status, reason string) (bool, error) {
	res, err := r.s.db.ExecContext(ctx, `
		UPDATE restore_jobs
		SET status = $3, failure_reason = $4, updated_at = NOW()
		WHERE id = $1 AND status = 'RUNNING' AND owner = $2`,
		id, fencedBy, status, reason)
	if err != nil {
		return false, fmt.Errorf("settle fenced restore job: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// FindRestoreJob resolves a job within one project. The row names two
// projects — the source that was dumped and the new project it was restored
// into — and both are legitimate readers of their own restore, so either side
// matches. Every other project gets no row at all: scoping here, in the query,
// means no caller can reach a job by id alone (EXC-399).
const findRestoreJobSQL = `
		SELECT id, source_project_id, new_project_id, new_project_name, mode, status, current_step, target_kind, target_value, failure_reason, owner, heartbeat_at, created_at, updated_at
		FROM restore_jobs
		WHERE id = $1 AND ($2 IN (source_project_id, new_project_id))`

func (r *RestoreJobsStore) FindRestoreJob(ctx context.Context, projectID, id string) (*domain.RestoreJob, error) {
	row := r.s.db.QueryRowContext(ctx, findRestoreJobSQL, id, projectID)
	return scanPgRestoreJob(row)
}

const restoreJobColumns = `
		SELECT id, source_project_id, new_project_id, new_project_name, mode, status, current_step, target_kind, target_value, failure_reason, owner, heartbeat_at, created_at, updated_at
		FROM restore_jobs`

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryRestoreJobs(ctx context.Context, db querier, query string, args ...any) ([]domain.RestoreJob, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query restore_jobs: %w", err)
	}
	defer rows.Close()

	out := []domain.RestoreJob{}
	for rows.Next() {
		j, err := scanPgRestoreJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}

func (r *RestoreJobsStore) ListRunningRestoreJobs(ctx context.Context) ([]domain.RestoreJob, error) {
	return queryRestoreJobs(ctx, r.s.db, restoreJobColumns+` WHERE status = 'RUNNING'`)
}

// ListInPlaceRestoreJobs is the project's in-place restores, oldest first (EXC-1268).
func (r *RestoreJobsStore) ListInPlaceRestoreJobs(ctx context.Context, projectID string) ([]domain.RestoreJob, error) {
	return queryRestoreJobs(ctx, r.s.db,
		restoreJobColumns+` WHERE source_project_id = $1 AND mode = 'in_place' ORDER BY created_at`, projectID)
}

func scanPgRestoreJob(s scannable) (*domain.RestoreJob, error) {
	var j domain.RestoreJob
	var name, step, val, reason, owner sql.NullString
	var created, updated, heartbeat time.Time
	err := s.Scan(&j.ID, &j.SourceProjectID, &j.NewProjectID, &name, &j.Mode, &j.Status,
		&step, &j.TargetKind, &val, &reason, &owner, &heartbeat, &created, &updated)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if name.Valid {
		j.NewProjectName = name.String
	}
	if step.Valid {
		j.CurrentStep = step.String
	}
	if val.Valid {
		j.TargetValue = val.String
	}
	if reason.Valid {
		j.FailureReason = reason.String
	}
	if owner.Valid {
		j.Owner = owner.String
	}
	j.HeartbeatAt = heartbeat.UTC().Format(time.RFC3339Nano)
	j.CreatedAt = created.UTC().Format(time.RFC3339)
	j.UpdatedAt = updated.UTC().Format(time.RFC3339)
	return &j, nil
}
