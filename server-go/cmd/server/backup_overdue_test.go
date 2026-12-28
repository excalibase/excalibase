package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type scheduleTableStore struct{ storage.PlatformStore }

func (scheduleTableStore) BackupSchedules() storage.BackupScheduleStore { return nil }

func TestTheBackupOverdueCheckStartsWithAStoreAndAlerts(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backups := service.NewBackupServiceWithAdapters(store, nil, "")
	alerts := service.NewAlertingService(t.TempDir())
	for name, client := range map[string]k8s.KubeClient{"cluster": k8s.NewMockClient(), "single host": nil} {
		stop := startBackupOverdueCheck(overdueCheckDeps{sqlStore: scheduleTableStore{}, lock: noLeader{},
			kube: client, instances: store, backups: backups, alerts: alerts})
		if stop == nil {
			t.Fatalf("%s: no check was started", name)
		}
		stop()
	}
	if stop := startBackupOverdueCheck(overdueCheckDeps{instances: store, backups: backups}); stop != nil {
		t.Fatal("started with nowhere to raise an alert")
	}
}

func TestWiringTheBackupWatchNeedsABackupHandler(t *testing.T) {
	stop := wireBackupWatch(config.AppConfig{}, nil, nil, nil, &handlerDeps{}, nil, nil)
	stop()
	store := bootInstanceStore(t)
	deps := &handlerDeps{backupHandler: handler.NewBackupHandler(service.NewBackupServiceWithAdapters(store, nil, ""))}
	wireBackupWatch(config.AppConfig{}, nil, nil, store, deps, nil, nil)()
}
