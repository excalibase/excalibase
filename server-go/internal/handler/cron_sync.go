// Phase 8.5 — helpers to thread the cron-job sync transaction across
// the function deploy. Pulled out of function.go to keep that file
// focused on the HTTP layer.
package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// beginCronSync opens a transaction on the project DB as the scheduler's
// login and synchronises the bundle's cron registry with the cron_jobs table
// inside that transaction. Registration created the table; this login could
// not create it (EXC-623). Returns the open
// transaction and a commit callback so the caller can commit only on
// successful deploy.
//
// When the handler has no scheduler resolver (h.schedulerDBFn == nil) or
// the bundle declared no crons, this returns (nil, no-op, nil) — the
// caller still drives the same flow but the rollback path is a no-op.
func (h *FunctionHandler) beginCronSync(
	ctx context.Context,
	projectID, functionID string,
	cronJobs json.RawMessage,
) (*sql.Tx, func() error, error) {
	noop := func() error { return nil }
	// No project DB wired (tests) — skip
	// the sync but stay on the same code path so a redeploy that drops
	// crons doesn't accidentally leave a stale row table behind in
	// environments that do have a DB.
	if h.schedulerDBFn == nil {
		return nil, noop, nil
	}
	db, err := h.schedulerDBFn(ctx, projectID)
	if (errors.Is(err, domain.ErrPostgresOnly) || errors.Is(err, domain.ErrNoDatabase)) && !declaresCronJobs(cronJobs) {
		// A MySQL project and one without a database have no cron tables, and this function adds none.
		return nil, noop, nil
	}
	if err != nil {
		return nil, noop, fmt.Errorf("open project db: %w", err)
	}
	// Empty registry path: still open a tx so the redeploy-without-crons
	// case can DELETE this function's rows atomically with the deploy.
	var rows []scheduler.CronJobRow
	if len(cronJobs) > 0 {
		if err := json.Unmarshal(cronJobs, &rows); err != nil {
			return nil, noop, fmt.Errorf("parse cron registry: %w", err)
		}
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, noop, fmt.Errorf("begin cron tx: %w", err)
	}
	if err := scheduler.SyncCronJobs(ctx, tx, projectID, functionID, rows, h.cronOwnerGone(projectID)); err != nil {
		_ = tx.Rollback()
		return nil, noop, fmt.Errorf("sync cron jobs: %w", err)
	}
	commit := func() error {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit cron tx: %w", err)
		}
		h.wakeCron(ctx, projectID, len(rows))
		return nil
	}
	return tx, commit, nil
}

// cronOwnerGone says whether a function that owns a job name has been deleted.
func (h *FunctionHandler) cronOwnerGone(projectID string) scheduler.OwnerGone {
	return func(functionID string) (bool, error) {
		fn, err := h.store.Get(projectID, functionID)
		if errors.Is(err, edgefn.ErrUnreadableRecord) {
			return false, nil // it is there: its job names stay its own
		}
		if err != nil {
			return false, fmt.Errorf("read function %s: %w", functionID, err)
		}
		return fn == nil, nil
	}
}

// forgetDeleted drops what is kept of a deleted function, its scheduled jobs included. The function is gone by now,
// so a job table that cannot be written is only logged: its names are free for the next deploy that asks.
func (h *FunctionHandler) forgetDeleted(ctx context.Context, projectID, functionID string) {
	h.loads.forget(projectID + "/" + functionID)
	ctx, cancel := context.WithTimeout(ctx, cronCleanupWait)
	defer cancel()
	_, commit, err := h.beginCronSync(ctx, projectID, functionID, nil)
	if err == nil {
		err = commit()
	}
	if err != nil {
		log.Printf("WARN: remove the scheduled jobs of %s/%s: %v", safeLog(projectID), safeLog(functionID), err)
	}
}

// cronCleanupWait bounds the removal of a deleted function's jobs.
const cronCleanupWait = 5 * time.Second

// wakeCron marks the project's cron row due now after a deploy that declares
// jobs, so the first run is not left to the safety interval. The deploy has
// committed, so a failed wake is logged, not returned.
func (h *FunctionHandler) wakeCron(ctx context.Context, projectID string, jobs int) {
	if h.dueNotify == nil || jobs == 0 {
		return
	}
	ctx, cancel := wakeContext(ctx)
	defer cancel()
	if err := h.dueNotify(ctx, storage.DueFunctionCron, projectID, time.Now()); err != nil {
		log.Printf("scheduler: wake the cron row of %s: %v", projectID, err)
	}
}

// rollbackCronSync is the cleanup path called when the runtime deploy
// fails. Safe to call with a nil tx (the no-DB path).
func rollbackCronSync(tx *sql.Tx) error {
	if tx == nil {
		return nil
	}
	if err := tx.Rollback(); err != nil {
		log.Printf("WARN: cron sync rollback: %v", err)
		return err
	}
	return nil
}

// declaresCronJobs reports whether a bundle's cron registry names any job.
func declaresCronJobs(cronJobs json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(cronJobs))
	return trimmed != "" && trimmed != "null" && trimmed != "[]"
}
