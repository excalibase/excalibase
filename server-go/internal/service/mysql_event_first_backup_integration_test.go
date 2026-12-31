//go:build integration

package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1404: the first backup of a restore in place and of a copy of now, with the real MySQL: refused by name, then taken.
func TestTheFirstBackupOfARestoreAndACopyNamesTheEvent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	prov := provisioner.NewDockerMySQLProvisioner(docker)
	id := fmt.Sprintf("first-backup-%d", time.Now().UnixNano()%1_000_000)
	t.Cleanup(func() { _ = prov.RemoveData(context.Background(), id) })
	made, err := prov.Provision(ctx, domain.ProvisioningRequest{ProjectName: id, DBType: domain.MySQL, DatabaseName: "shop"},
		config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatal(err)
	}
	on := true
	inst := heldMySQLInstance(domain.ModeDocker)
	inst.ProjectID, inst.Namespace, inst.DatabaseName, inst.BackupEnabled, inst.Status = id, made.Namespace, "shop", &on, string(domain.StatusActive)
	store := emptyInstanceStore(t)
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{Docker: docker, MySQL: prov, Streamer: NewDockerStreamer(docker.RawClient()),
		Uploader: newFakeS3Uploader(), Records: &fakeBackupRecordStore{}, Bucket: "it", KeyPrefix: "backups/", Instances: store})
	sql := func(text string) {
		t.Helper()
		if out, err := docker.ExecInContainerStdin(ctx, made.Namespace, append(mysqlRootBatch(), "shop"), text); err != nil {
			t.Fatal(out, err)
		}
	}
	_, restorer := newInPlaceWorld(t, inPlaceProject())
	svc := NewBackupServiceWithAdapters(store, nil, "")
	svc.RegisterEngineAdapter(domain.ModeDocker, domain.MySQL, adapter)
	first := map[string]func() error{
		"restore in place": func() error { _, err := restorer.safetyPoint(ctx, adapter, inst); return err },
		"copy of now":      func() error { _, err := svc.pinCopyToNow(ctx, inst, adapter, copyNow()); return err },
	}
	sql("CREATE EVENT tick ON SCHEDULE EVERY 1 DAY DO SELECT 'a;;b';")
	for name, take := range first {
		err := take()
		t.Logf("%s: the customer reads: %s", name, publicRestoreFailure(err))
		requireNamesTheEvent(t, err)
	}
	sql("DROP EVENT tick;")
	if err := first["copy of now"](); err != nil {
		t.Errorf("dropped, then copied: %v", err)
	}
	if _, err := adapter.TakeSafetyBackup(ctx, inst); err != nil {
		t.Errorf("dropped, then the restore's first backup: %v", err)
	}
}
