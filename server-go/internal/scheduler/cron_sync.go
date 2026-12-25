// Phase 8.5 — deploy-time cron sync.
//
// Function bundles declare their cron registry via `cronJobs()` from
// @excalibase/server. The bundler captures the registry as a JSON array
// of `{name, schedule, fnRef, args}` rows on Function.CronJobs. At deploy
// time the platform syncs that array to the `excalibase.excalibase_cron_jobs` table
// so the CronRunner can find each job at its next due time.
//
// The sync runs inside the caller-supplied transaction so it commits or
// rolls back together with the rest of the deploy. Idempotent: deploying
// the same bundle twice is a no-op net change.

package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// CronJobRow models one entry in Function.CronJobs.
type CronJobRow struct {
	Name     string          `json:"name"`
	Schedule json.RawMessage `json:"schedule"`
	FnRef    struct {
		ModuleName string `json:"moduleName"`
		ExportName string `json:"exportName"`
	} `json:"fnRef"`
	Args json.RawMessage `json:"args"`
}

// SyncCronJobs replaces every row owned by (projectID, functionID) with
// the supplied list, atomically inside `tx`. Behaviour:
//
//   - rows whose name is no longer in `jobs` are DELETEd
//   - rows whose name is present are UPSERTed (schedule, args, fnRef may
//     have changed)
//   - rows owned by a different function in the same project are left
//     alone — cron names are unique within a project (the primary key
//     enforces it), so a name another function owns refuses the sync with
//     *CronNameTakenError. A row without an owner, or whose owner ownerGone
//     says no longer exists, is taken over. ownerGone may be nil.
//
// `jobs` may be nil/empty — in that case all rows owned by this function
// are deleted (the "redeploy without crons.ts" case).
//
// The function ID is required so deletions stay scoped; cron names are
// not globally unique across functions in the original Phase 8 table.
// The function_id column is added by EnsureTables.
func SyncCronJobs(
	ctx context.Context,
	tx *sql.Tx,
	projectID, functionID string,
	jobs []CronJobRow,
	ownerGone OwnerGone,
) error {
	if projectID == "" {
		return fmt.Errorf("sync cron: project id is required")
	}
	if functionID == "" {
		return fmt.Errorf("sync cron: function id is required")
	}

	// Build the set of names that should survive after this sync.
	wantedNames := make(map[string]struct{}, len(jobs))
	for _, j := range jobs {
		if j.Name == "" {
			return fmt.Errorf("sync cron: row missing name")
		}
		if len(j.Schedule) > 0 {
			if err := ValidateSchedule(j.Schedule); err != nil {
				return fmt.Errorf("cron job %q: %w", j.Name, err)
			}
		}
		wantedNames[j.Name] = struct{}{}
	}

	// 1. DELETE rows owned by this function whose name is NOT in `jobs`.
	//    Done before the UPSERT loop so a renamed cron (old name → new
	//    name) doesn't accidentally leave both rows live.
	if len(wantedNames) == 0 {
		return deleteAllCronRows(ctx, tx, projectID, functionID)
	}
	if err := deleteStaleCronRows(ctx, tx, projectID, functionID, wantedNames); err != nil {
		return err
	}

	// 2. UPSERT every row in the bundle.
	return upsertCronRows(ctx, tx, projectID, functionID, jobs, ownerGone)
}

// deleteAllCronRows clears every cron row owned by this function — the
// "redeploy without crons.ts" case where no schedules should survive.
func deleteAllCronRows(ctx context.Context, tx *sql.Tx, projectID, functionID string) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM excalibase.excalibase_cron_jobs
		 WHERE project_id = $1 AND function_id = $2
	`, projectID, functionID); err != nil {
		return fmt.Errorf("sync cron: clear function rows: %w", err)
	}
	return nil
}

// deleteStaleCronRows removes rows owned by this function whose name is not in
// wantedNames, so a renamed cron doesn't leave its old row live.
func deleteStaleCronRows(ctx context.Context, tx *sql.Tx, projectID, functionID string, wantedNames map[string]struct{}) error {
	names := make([]string, 0, len(wantedNames))
	for n := range wantedNames {
		names = append(names, n)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM excalibase.excalibase_cron_jobs
		 WHERE project_id = $1
		   AND function_id = $2
		   AND name <> ALL($3::text[])
	`, projectID, functionID, asTextArray(names)); err != nil {
		return fmt.Errorf("sync cron: delete stale rows: %w", err)
	}
	return nil
}

// CronNameTakenError is a job name that another function of the project owns.
type CronNameTakenError struct{ Name string }

func (e *CronNameTakenError) Error() string {
	return fmt.Sprintf("cron job name %q is used by another function", e.Name)
}

// OwnerGone says whether the function that owns a job name no longer exists.
type OwnerGone func(functionID string) (bool, error)

// upsertCronSQL writes a row unless another function owns its name. $8 names one more owner that may be replaced.
const upsertCronSQL = `
	INSERT INTO excalibase.excalibase_cron_jobs AS job
	  (name, project_id, function_id, module_name, export_name, args, schedule)
	VALUES
	  ($1, $2, $3, $4, $5, $6, $7)
	ON CONFLICT (project_id, name) DO UPDATE
	  SET function_id  = EXCLUDED.function_id,
	      module_name  = EXCLUDED.module_name,
	      export_name  = EXCLUDED.export_name,
	      args         = EXCLUDED.args,
	      schedule     = EXCLUDED.schedule
	  WHERE job.function_id IN ('', EXCLUDED.function_id, $8)
`

// upsertCronRows inserts or updates every row in the bundle. The PRIMARY KEY
// (project_id, name) drives the ON CONFLICT clause; function_id is set on
// insert so the next sync can scope its delete back to us. Rows are written in
// name order, so two deploys sharing names do not deadlock.
func upsertCronRows(ctx context.Context, tx *sql.Tx, projectID, functionID string, jobs []CronJobRow, ownerGone OwnerGone) error {
	ordered := slices.SortedFunc(slices.Values(jobs), func(a, b CronJobRow) int { return strings.Compare(a.Name, b.Name) })
	for _, j := range ordered {
		args := j.Args
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		if len(j.Schedule) == 0 {
			return fmt.Errorf("sync cron: row %q missing schedule", j.Name)
		}
		if j.FnRef.ModuleName == "" || j.FnRef.ExportName == "" {
			return fmt.Errorf("sync cron: row %q missing fnRef", j.Name)
		}
		values := []any{j.Name, projectID, functionID, j.FnRef.ModuleName, j.FnRef.ExportName, []byte(args), []byte(j.Schedule)}
		written, err := upsertCronRow(ctx, tx, values, "")
		if err == nil && !written {
			written, err = takeFromGoneOwner(ctx, tx, values, projectID, j.Name, ownerGone)
		}
		if err != nil {
			return fmt.Errorf("sync cron: upsert row %q: %w", j.Name, err)
		}
		if !written {
			return &CronNameTakenError{Name: j.Name}
		}
	}
	return nil
}

func upsertCronRow(ctx context.Context, tx *sql.Tx, values []any, replaceable string) (bool, error) {
	result, err := tx.ExecContext(ctx, upsertCronSQL, append(slices.Clone(values), replaceable)...)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows > 0, err
}

// takeFromGoneOwner writes over a row left by a function that no longer exists. The refused write holds the row's
// lock, and the owner is looked up after it: a deploy saves its function before it commits its jobs.
func takeFromGoneOwner(ctx context.Context, tx *sql.Tx, values []any, projectID, name string, ownerGone OwnerGone) (bool, error) {
	if ownerGone == nil {
		return false, nil
	}
	var owner string
	if err := tx.QueryRowContext(ctx, `SELECT function_id FROM excalibase.excalibase_cron_jobs WHERE project_id = $1 AND name = $2`,
		projectID, name).Scan(&owner); err != nil {
		return false, fmt.Errorf("read the owner: %w", err)
	}
	gone, err := ownerGone(owner)
	if err != nil || !gone {
		return false, err
	}
	return upsertCronRow(ctx, tx, values, owner)
}
