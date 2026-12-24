package service

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A restore that could not put the database back leaves the project stopped, its row naming the backup that
// holds the data. Retention must not take that copy, however long nobody acts (EXC-1223). The platform's own
// purge skips such a project; CloudNativePG's runs inside the cluster and is held on its ObjectStore.

// BackupKeeper is an adapter whose engine removes expired backups on its own and can be told to stop.
type BackupKeeper interface {
	KeepBackups(ctx context.Context, inst *domain.DatabaseInstance, keep bool) error
}

// KeepBackups holds, or releases, the retention of the project's own backup stores. See BackupKeeper.
func (a *K8sBackupAdapter) KeepBackups(ctx context.Context, inst *domain.DatabaseInstance, keep bool) error {
	stores, err := a.k8sClient.ListCRDs(ctx, k8s.ObjectStoreGVR, inst.Namespace)
	if err != nil {
		return fmt.Errorf("list backup object stores: %w", err)
	}
	// The project's first store, and the one each major upgrade added.
	own := inst.Infra.BackupObjectStore()
	for _, store := range stores {
		if name := store.GetName(); name != own && !strings.HasPrefix(name, own+"-pg") {
			continue
		}
		next, changed := k8s.HoldRetention(store, keep)
		if !changed {
			continue
		}
		if err := a.k8sClient.UpdateCRD(ctx, k8s.ObjectStoreGVR, inst.Namespace, next); err != nil {
			return fmt.Errorf("set the retention of %s: %w", store.GetName(), err)
		}
		log.Printf("backup retention: %s: store %s held=%t", inst.ProjectID, store.GetName(), keep)
	}
	return nil
}

// keepNamedBackups holds retention while the project is being restored, stopped by a restore, or its row
// still names a copy, and releases it once the project is back in service with none named. A resume clears the
// row's sentence, so a resumed project is released.
func keepNamedBackups(ctx context.Context, adapter BackupAdapter, inst *domain.DatabaseInstance) error {
	keeper, ok := adapter.(BackupKeeper)
	if !ok {
		return nil
	}
	if inst.Status == string(domain.StatusRestoring) || firstNamedBackup(inst.FailureReason) != "" {
		return keeper.KeepBackups(ctx, inst, true)
	}
	if inst.Status == string(domain.StatusActive) {
		return keeper.KeepBackups(ctx, inst, false)
	}
	return nil
}
