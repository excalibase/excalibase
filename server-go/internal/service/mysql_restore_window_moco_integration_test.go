//go:build integration

package service

import (
	"context"
	"os"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1268 on a real operator: a database replaced by a restore is backed up at once, and rows written after
// it can be restored to within minutes.
func TestMOCORestoreWindowMovesOnAfterARestore(t *testing.T) {
	kubeconfig := os.Getenv("MOCO_IT_KUBECONFIG")
	if kubeconfig == "" {
		t.Skip("MOCO_IT_KUBECONFIG is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := newMOCOLab(t, client, 1)
	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE TABLE app.notes (id INT AUTO_INCREMENT PRIMARY KEY, body TEXT)", insertMOCONotes(20))
	lab.backup(ctx, t)

	safety, err := lab.adapter.TakeSafetyBackup(ctx, lab.inst)
	if err != nil {
		t.Fatalf("TakeSafetyBackup: %v", err)
	}
	target, err := lab.adapter.InPlaceRecoveryTarget(ctx, lab.inst, domain.RestoreRequest{BackupID: safety})
	if err != nil {
		t.Fatalf("InPlaceRecoveryTarget: %v", err)
	}
	if err := lab.adapter.ReplaceDatabase(ctx, lab.inst, target); err != nil {
		t.Fatalf("ReplaceDatabase: %v", err)
	}
	if err := lab.adapter.AdmitCustomers(ctx, lab.inst); err != nil {
		t.Fatalf("AdmitCustomers: %v", err)
	}
	replaced := time.Now().UTC()
	if err := lab.adapter.BackupReplaced(ctx, lab.inst); err != nil {
		t.Fatalf("BackupReplaced: %v", err)
	}
	for noted := ""; noted == ""; time.Sleep(3 * time.Second) {
		cluster, err := client.GetCRD(ctx, k8s.MOCOClusterGVR, lab.namespace, k8s.MySQLClusterName(lab.inst.Infra))
		if err != nil {
			t.Fatalf("the restored database noted no backup: %v", err)
		}
		noted, _, _ = unstructured.NestedString(cluster.Object, "status", "backup", "time")
	}
	t.Logf("backup of the restored database noted %s after the replace", time.Since(replaced).Round(time.Second))

	lab.sql(ctx, t, lab.namespace, lab.project, insertMOCONotes(10))
	// A time is restored only once it is well after the backup.
	time.Sleep(storeClockSlack + 2*time.Second)
	later := time.Now().UTC().Truncate(time.Second)
	time.Sleep(1100 * time.Millisecond)
	if err := lab.adapter.ShipBinlogs(ctx, lab.inst); err != nil {
		t.Fatalf("ShipBinlogs: %v", err)
	}
	window, err := lab.adapter.RestoreWindow(ctx, lab.inst)
	if err != nil || window.Latest.Before(later) {
		t.Fatalf("window %v (%v) does not reach %s", window, err, later.Format(time.RFC3339))
	}
	t.Logf("window: %s", window)
	if err := lab.adapter.CheckRestoreTarget(ctx, lab.inst, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: later}}); err != nil {
		t.Fatalf("a time after the restore: %v", err)
	}
	if len(window.Gaps) > 0 {
		inside := window.Gaps[len(window.Gaps)-1].From.Add(time.Second)
		err := lab.adapter.CheckRestoreTarget(ctx, lab.inst, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: inside}})
		t.Logf("a time that was not saved: %v", err)
	}
}
