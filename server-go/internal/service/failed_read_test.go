package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1422: a project row that could not be read is not a project that is not there.

var errStoreDown = errors.New("dial tcp: connection refused")

func projectReads() map[string]func(storage.InstanceStore) error {
	ctx := context.Background()
	const id = "p1"
	backups := func(store storage.InstanceStore) *BackupService {
		return &BackupService{store: store, inPlace: &InPlaceRestore{}}
	}
	prov := func(store storage.InstanceStore) *ProvisioningService { return &ProvisioningService{store: store} }
	return map[string]func(storage.InstanceStore) error{
		"restore point check": func(s storage.InstanceStore) error {
			return backups(s).CheckInPlaceRestorePoint(ctx, id, domain.RestoreRequest{})
		},
		"restore in place": func(s storage.InstanceStore) error {
			return backups(s).RestoreInPlace(ctx, id, domain.RestoreRequest{})
		},
		"manual backup": func(s storage.InstanceStore) error { _, err := backups(s).TriggerManualBackup(ctx, id); return err },
		"scheduled backup": func(s storage.InstanceStore) error {
			_, err := backups(s).TriggerScheduledBackup(ctx, id)
			return err
		},
		"asked for backup": func(s storage.InstanceStore) error {
			_, err := backups(s).TriggerRequestedBackup(ctx, id)
			return err
		},
		"backups configured": func(s storage.InstanceStore) error { _, err := backups(s).BackupsConfigured(id); return err },
		"latest backup":      func(s storage.InstanceStore) error { _, err := backups(s).LatestBackupID(ctx, id); return err },
		"newest backup": func(s storage.InstanceStore) error {
			_, err := backups(s).NewestCompletedBackup(ctx, id)
			return err
		},
		"backup status":  func(s storage.InstanceStore) error { _, err := backups(s).BackupStatus(ctx, id, "b"); return err },
		"restore window": func(s storage.InstanceStore) error { _, err := backups(s).RestoreWindow(ctx, id); return err },
		"latest restore point": func(s storage.InstanceStore) error {
			_, err := backups(s).LatestRestorePoint(ctx, id)
			return err
		},
		"copy source": func(s storage.InstanceStore) error {
			_, _, _, err := backups(s).copySource(ctx, id, domain.RestoreRequest{})
			return err
		},
		"wal lag": func(s storage.InstanceStore) error { _, err := backups(s).GetWalLag(ctx, id); return err },
		"audit logs": func(s storage.InstanceStore) error {
			_, err := (&AuditService{store: s}).GetAuditLogs(ctx, id, 1)
			return err
		},
		"audit settings": func(s storage.InstanceStore) error {
			_, err := (&AuditService{store: s}).GetAuditConfig(ctx, id)
			return err
		},
		"metrics": func(s storage.InstanceStore) error {
			_, err := (&MetricsService{store: s}).GetCurrentMetrics(ctx, id)
			return err
		},
		"apply migration": func(s storage.InstanceStore) error {
			_, err := (&MigrationService{store: s}).ApplyMigration(ctx, id, domain.MigrationRequest{Version: "1", SQL: "SELECT 1"})
			return err
		},
		"plan migrations": func(s storage.InstanceStore) error {
			_, err := (&MigrationService{store: s}).PlanMigrations(ctx, id, []domain.MigrationRequest{{Version: "1", SQL: "SELECT 1"}})
			return err
		},
		"snapshot": func(s storage.InstanceStore) error {
			_, err := (&SnapshotService{store: s}).PrepareSnapshot(ctx, id, domain.SnapshotExportRequest{})
			return err
		},
		"performance": func(s storage.InstanceStore) error {
			_, err := (&PerformanceService{store: s}).runningInstance(id)
			return err
		},
		"pause": func(s storage.InstanceStore) error {
			_, err := (&PauseService{instances: s}).admitPause(ctx, id, "", nil, true)
			return err
		},
		"resume": func(s storage.InstanceStore) error {
			_, err := (&PauseService{instances: s}).admitResume(ctx, id, false, true)
			return err
		},
		"stuck retry": func(s storage.InstanceStore) error { return (&stuckRetry{}).confirm(context.Background(), s, id) },
		"idle pause": func(s storage.InstanceStore) error {
			return (&IdlePauseScheduler{instances: s}).stillIdle(ctx, id)()
		},
		"major upgrade status": func(s storage.InstanceStore) error {
			_, err := (&MajorUpgradeService{cfg: MajorUpgradeConfig{Instances: s}}).Status(ctx, id)
			return err
		},
		"major upgrade record": func(s storage.InstanceStore) error {
			return (&MajorUpgradeService{cfg: MajorUpgradeConfig{Instances: s}}).setStatus(id, "", "", "")
		},
		"delete: record the request": func(s storage.InstanceStore) error {
			return prov(s).recordDeletionRequest(id, DeprovisionOptions{})
		},
		"delete: schedule the recorded": func(s storage.InstanceStore) error { return prov(s).scheduleRecordedDeletion(ctx, id) },
		"delete: admit": func(s storage.InstanceStore) error {
			_, _, err := prov(s).admitDeletion(ctx, id, DeprovisionOptions{}, nil)
			return err
		},
		"delete: during an upgrade": func(s storage.InstanceStore) error {
			_, err := prov(s).scheduleOpenUpgrade(ctx, id, DeprovisionOptions{})
			return err
		},
		"delete: mark pending": func(s storage.InstanceStore) error {
			_, err := prov(s).markPendingDeletion(ctx, id, DeprovisionOptions{})
			return err
		},
		"delete: change the choice": func(s storage.InstanceStore) error {
			keep := false // the other choice than the one recorded, so the row is read
			_, err := prov(s).updatePendingChoice(ctx, &domain.DatabaseInstance{ProjectID: id, DeletionDeleteBackups: true},
				DeprovisionOptions{DeleteBackups: &keep})
			return err
		},
		"delete: cancel": func(s storage.InstanceStore) error { return prov(s).CancelDeletion(ctx, id) },
		"delete: now": func(s storage.InstanceStore) error {
			_, err := prov(s).admitDeleteNow(ctx, id, DeprovisionOptions{})
			return err
		},
		"delete: may it": func(s storage.InstanceStore) error { return prov(s).checkDeletable(ctx, id, DeprovisionOptions{}) },
		"delete: again under the lease": func(s storage.InstanceStore) error {
			_, err := prov(s).recheckUnderLease(id, DeprovisionOptions{})
			return err
		},
		"delete: claim": func(s storage.InstanceStore) error {
			_, _, err := prov(s).claimDeletion(context.Background(), id, DeprovisionOptions{})
			return err
		},
		"delete: backups": func(s storage.InstanceStore) error { _, err := prov(s).PurgeBackups(ctx, id); return err },
		"add a replica": func(s storage.InstanceStore) error {
			p := prov(s)
			p.replicaBuilder = &kubeReplicaBuilder{}
			_, err := p.CreateReadReplica(ctx, id, ReplicaRequest{Name: "r"})
			return err
		},
		"list replicas":    func(s storage.InstanceStore) error { _, err := prov(s).ListReadReplicas(id); return err },
		"promotion source": func(s storage.InstanceStore) error { _, err := prov(s).promotionSource(ctx, id); return err },
		"promotion replica": func(s storage.InstanceStore) error {
			_, err := prov(s).promotionReplica(&domain.DatabaseInstance{ProjectID: "src"}, id)
			return err
		},
		"resume a promotion": func(s storage.InstanceStore) error {
			_, err := prov(s).prepareMarkedPromotion(ctx, id)
			return err
		},
	}
}

func saysNotThere(err error) bool {
	return errors.Is(err, ErrProjectNotFound) || errors.Is(err, storage.ErrProjectNotFound) ||
		strings.Contains(err.Error(), "not found")
}

func TestAProjectThatCannotBeReadIsNotSaidToBeGone(t *testing.T) {
	for name, read := range projectReads() {
		t.Run(name, func(t *testing.T) {
			store := fakestore.NewInstances()
			store.Err = errStoreDown
			err := read(store)
			if !errors.Is(err, errStoreDown) || saysNotThere(err) {
				t.Fatalf("answered %v; want the failed read, never not found", err)
			}
		})
	}
}

// The other direction: a project that really is not there is still not found.
func TestAProjectThatIsNotThereIsStillNotFound(t *testing.T) {
	for name, read := range projectReads() {
		t.Run(name, func(t *testing.T) {
			if err := read(fakestore.NewInstances()); err == nil || !saysNotThere(err) {
				t.Fatalf("answered %v; want not found", err)
			}
		})
	}
}
