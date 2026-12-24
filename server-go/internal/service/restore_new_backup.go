package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ReplacedDatabaseBackupper is an adapter that must be asked to back up a database a restore rebuilt: without
// one, no moment after the restore can be restored (EXC-1284). A cluster's operator does this by itself.
type ReplacedDatabaseBackupper interface {
	// BackupReplaced does nothing when the database that stands now already has a backup.
	BackupReplaced(ctx context.Context, inst *domain.DatabaseInstance) error
}

// replacedBackupLimit bounds that backup, which runs after the restore has answered.
const replacedBackupLimit = time.Hour

func (r *InPlaceRestore) backUpReplaced(ctx context.Context, cluster InPlaceCluster, projectID string) {
	backupper, ok := cluster.(ReplacedDatabaseBackupper)
	if !ok {
		return
	}
	inst, err := r.projectRow(projectID)
	if err != nil || inst.Status != string(domain.StatusActive) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replacedBackupLimit)
	r.newBackups.Add(1)
	go func() {
		defer r.newBackups.Done()
		defer cancel()
		if err := backupper.BackupReplaced(ctx, inst); err != nil {
			log.Printf("ERROR: in-place restore %s: back up the rebuilt database: %v", projectID, err)
		}
	}()
}

// BackupReplaced takes a run of a rebuilt MySQL server now rather than at the sweep's next pass.
func (a *HostMySQLBackupAdapter) BackupReplaced(ctx context.Context, inst *domain.DatabaseInstance) error {
	due, err := a.BackupDue(ctx, inst)
	if err != nil || !due {
		return err
	}
	_, err = a.RunScheduled(ctx, inst)
	return err
}
