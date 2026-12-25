package service

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

// EXC-1268: a restored server has no backup of its own, so nothing written to it can be restored to until
// one is taken. MOCO takes none by itself before the next scheduled run.

func rebuild(lab *mysqlShipLab, uid string) {
	cluster := lab.mock.CRDs[sourceClusterKey]
	cluster.SetUID(types.UID(uid))
	unstructured.RemoveNestedField(cluster.Object, "status", "backup")
}

func TestMySQLSweepBacksUpARebuiltClusterAtOnce(t *testing.T) {
	sweep, lab, _, _ := newRoomSweep(t)
	rebuild(lab, "first")
	sweep.Sweep(context.Background())
	lab.now = lab.now.Add(time.Minute)
	rebuild(lab, "second")
	sweep.Sweep(context.Background())
	if got := manualJobs(lab); got != 2 {
		t.Fatalf("%d backups started, want one for each server that stood", got)
	}
}

func TestMySQLRestoredDatabaseIsBackedUpAtOnce(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.cronJob()
	rebuild(lab, "restored")
	if err := lab.adapter.BackupReplaced(context.Background(), lab.source); err != nil {
		t.Fatal(err)
	}
	if got := manualJobs(lab); got != 1 {
		t.Fatalf("%d backups of the restored database, want 1", got)
	}
}

func TestMySQLDatabaseThatWasNotReplacedIsNotBackedUpAgain(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.cronJob()
	if err := lab.adapter.BackupReplaced(context.Background(), lab.source); err != nil {
		t.Fatal(err)
	}
	if got := manualJobs(lab); got != 0 {
		t.Fatalf("%d backups of a database that already has one", got)
	}
}

// MOCO makes the backup schedule after the restore links the policy, a moment later.
func TestMySQLRestoredDatabaseBackupWaitsForItsSchedule(t *testing.T) {
	lab := newMySQLShipLab(t)
	rebuild(lab, "restored")
	var waited time.Duration
	lab.adapter.SetReadyPoller(steppedPoller(&waited, func(time.Duration) { lab.cronJob() }))
	if err := lab.adapter.BackupReplaced(context.Background(), lab.source); err != nil {
		t.Fatal(err)
	}
	if got := manualJobs(lab); got != 1 {
		t.Fatalf("%d backups, want 1 once the schedule is there", got)
	}
}
