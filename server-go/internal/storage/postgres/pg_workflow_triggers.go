package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/lib/pq"
)

const (
	unsyncedSchedulesSQL = `SELECT w.project_id, w.id, w.current_revision, r.compiled FROM workflows w JOIN workflow_revisions r ON r.project_id = w.project_id AND r.workflow_id = w.id AND r.revision = w.current_revision LEFT JOIN workflow_trigger_sync s ON s.workflow_id = w.id WHERE w.deleted_at IS NULL AND s.revision IS DISTINCT FROM w.current_revision ORDER BY w.updated_at, w.id LIMIT $1`
	markSchedulesSQL     = `INSERT INTO workflow_trigger_sync (workflow_id, project_id, revision) VALUES ($1, $2, $3) ON CONFLICT (workflow_id) DO UPDATE SET revision = EXCLUDED.revision`
	dropSchedulesSQL     = `DELETE FROM workflow_triggers WHERE project_id = $1 AND workflow_id = $2 AND NOT (trigger_id = ANY($3))`
	// An unchanged cron and timezone keep the time they were going to fire at.
	upsertScheduleSQL  = `INSERT INTO workflow_triggers (project_id, workflow_id, trigger_id, cron, timezone, recover_missed, next_fire_at) VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (workflow_id, trigger_id) DO UPDATE SET recover_missed = EXCLUDED.recover_missed, next_fire_at = CASE WHEN workflow_triggers.cron = EXCLUDED.cron AND workflow_triggers.timezone = EXCLUDED.timezone THEN workflow_triggers.next_fire_at ELSE EXCLUDED.next_fire_at END, cron = EXCLUDED.cron, timezone = EXCLUDED.timezone`
	dueSchedulesSQL    = `SELECT t.project_id, t.workflow_id, t.trigger_id, t.cron, t.timezone, t.recover_missed, t.next_fire_at FROM workflow_triggers t JOIN workflows w ON w.project_id = t.project_id AND w.id = t.workflow_id WHERE t.next_fire_at <= $1 AND w.deleted_at IS NULL ORDER BY t.next_fire_at LIMIT $2`
	advanceScheduleSQL = `UPDATE workflow_triggers SET next_fire_at = $5 WHERE project_id = $1 AND workflow_id = $2 AND trigger_id = $3 AND next_fire_at = $4`
)

// UnsyncedSchedules lists workflows whose live schedules are not those of their
// current revision. It reads across projects.
func (s *Store) UnsyncedSchedules(ctx context.Context, limit int) ([]model.ScheduleSource, error) {
	out, err := queryAll(ctx, s.db, func(row rowScanner) (model.ScheduleSource, error) {
		var source model.ScheduleSource
		var compiled []byte
		err := row.Scan(&source.ProjectID, &source.WorkflowID, &source.Revision, &compiled)
		source.Compiled = compiled
		return source, err
	}, unsyncedSchedulesSQL, limit)
	if err != nil {
		return nil, fmt.Errorf("list unsynced workflow schedules: %w", err)
	}
	return out, nil
}

// SaveSchedules replaces a workflow's schedules with those of one revision.
func (s *Store) SaveSchedules(ctx context.Context, source model.ScheduleSource, schedules []model.Schedule) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		// First, so that two replicas saving the same workflow take turns.
		if _, err := tx.ExecContext(ctx, markSchedulesSQL, source.WorkflowID, source.ProjectID, source.Revision); err != nil {
			return err
		}
		keep := make([]string, 0, len(schedules))
		for _, schedule := range schedules {
			keep = append(keep, schedule.TriggerID)
		}
		if _, err := tx.ExecContext(ctx, dropSchedulesSQL, source.ProjectID, source.WorkflowID, pq.Array(keep)); err != nil {
			return err
		}
		for _, schedule := range schedules {
			if _, err := tx.ExecContext(ctx, upsertScheduleSQL, source.ProjectID, source.WorkflowID, schedule.TriggerID,
				schedule.Cron, schedule.Timezone, schedule.RecoverMissed, schedule.NextFireAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save workflow schedules: %w", err)
	}
	return nil
}

// DueSchedules lists schedules whose time has come, those of disabled workflows
// included: they move on without starting anything.
func (s *Store) DueSchedules(ctx context.Context, now time.Time, limit int) ([]model.Schedule, error) {
	out, err := queryAll(ctx, s.db, func(row rowScanner) (model.Schedule, error) {
		var schedule model.Schedule
		err := row.Scan(&schedule.ProjectID, &schedule.WorkflowID, &schedule.TriggerID, &schedule.Cron,
			&schedule.Timezone, &schedule.RecoverMissed, &schedule.NextFireAt)
		return schedule, err
	}, dueSchedulesSQL, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list due workflow schedules: %w", err)
	}
	return out, nil
}

// AdvanceSchedule moves a schedule on if nobody else has since it was read.
func (s *Store) AdvanceSchedule(ctx context.Context, read model.Schedule, next time.Time) error {
	if _, err := s.db.ExecContext(ctx, advanceScheduleSQL, read.ProjectID, read.WorkflowID, read.TriggerID,
		read.NextFireAt, next); err != nil {
		return fmt.Errorf("advance workflow schedule: %w", err)
	}
	return nil
}
