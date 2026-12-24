package service

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// A restore replaces only a database it can copy first, with one exception: the
// database standing there is one a failed restore of ours built, and the row
// names a copy taken before that. Then the customer's data is in the copy, not
// in the database, and a copy that cannot be made must not keep them from it
// (EXC-1213).
//
// What is recorded is the identity of the database we built, not of the one it
// replaced: anything that recreates a database gives it a new identity, which
// then reads as "not ours" and keeps the copy mandatory.

// builtByRestore names the record, kept with the project's cleanup results.
const builtByRestore = "restore-built-database"

// ourBuild reports that a stopped project's database is the one a failed
// restore built, with the data from before it named on the row, and reads it
// before anything may start or recreate it. Anything not known reads as false.
func ourBuild(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance) (databaseState, bool, error) {
	records := parseRollbackLog(inst.RollbackLog)
	if namedWayBack(inst) == "" || len(records) == 0 {
		return databaseState{}, false, nil
	}
	now, err := databaseNow(ctx, cluster, inst)
	if err != nil || now.gone || now.id == "" {
		return now, false, err
	}
	return now, slices.ContainsFunc(records, func(r provisioner.CleanupResult) bool {
		return r.Name == builtByRestore && r.ForFailure == now.id
	}), nil
}

// noteBuiltDatabase records the database a failed restore left standing where
// the one it found was removed. A replace that says the original stayed records
// nothing, and one that cannot say never gets here.
func (r *InPlaceRestore) noteBuiltDatabase(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance, before databaseState, cause error) {
	if errors.Is(cause, ErrDatabaseNotReplaced) {
		return
	}
	now, err := databaseNow(ctx, cluster, inst)
	if err != nil || now.gone || now.id == "" || (!before.gone && now.id == before.id) {
		return
	}
	row, err := r.projectRow(inst.ProjectID)
	if err != nil || row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped {
		return
	}
	// Only an earlier note of ours is replaced; what else is unfinished stays.
	records := slices.DeleteFunc(parseRollbackLog(row.RollbackLog), func(r provisioner.CleanupResult) bool { return r.Name == builtByRestore })
	record, err := json.Marshal(append(records, provisioner.CleanupResult{Name: builtByRestore, OK: true, ForFailure: now.id}))
	if err == nil {
		row.RollbackLog = string(record)
		err = r.instances.UpdateIfStatus(row, string(domain.StatusRestoring))
	}
	if err != nil {
		// Without the record the next restore insists on a copy.
		log.Printf("in-place restore %s: record the database it built: %v", inst.ProjectID, err)
	}
}
