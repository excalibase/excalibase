package service

import (
	"context"
	"errors"
	"log"
	"runtime/debug"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// keepUploadSetting brings the store of a database made by an earlier release to today's number of
// parallel log uploads (EXC-1260). It runs in the renewal pass, which already visits every archiving
// project; a failure is logged and tried again on the next pass, and never fails the renewal.
func (r *BackupCredentialRenewer) keepUploadSetting(ctx context.Context, inst *domain.DatabaseInstance) {
	// MOCO ships MySQL's binlogs itself and has no ObjectStore.
	if inst.DBType == domain.MySQL || domain.IsBuildingStatus(inst.Status) {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("ERROR: parallel log uploads: project %s panicked: %v\n%s", inst.ProjectID, recovered, debug.Stack())
		}
	}()
	if err := r.raiseParallelUploads(ctx, inst); err != nil && !errors.Is(err, k8s.ErrClusterHasNoArchive) && !apierrors.IsNotFound(err) {
		log.Printf("WARNING: parallel log uploads: project %s is left as it was: %v", inst.ProjectID, err)
	}
}

func (r *BackupCredentialRenewer) raiseParallelUploads(ctx context.Context, inst *domain.DatabaseInstance) error {
	current, err := r.archiveStoreOf(ctx, inst)
	if err != nil {
		return err
	}
	next, changed, err := k8s.WithParallelWALUploads(current)
	if err != nil || !changed {
		return err
	}
	return r.cfg.Kube.UpdateCRD(ctx, k8s.ObjectStoreGVR, inst.Namespace, next)
}
