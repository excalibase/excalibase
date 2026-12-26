package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1219: whatever goes wrong once writes are stopped, a project never reads
// running over a database that silently refuses writes, and MOCO's clustering
// is never left stopped.

// lastOf reports whether, of the statements sent, the newest holding stop or
// resume is not a stop.
func lastOf(statements []string, stop, resume string) bool {
	open := true
	for _, statement := range statements {
		if strings.Contains(statement, stop) {
			open = false
		}
		if strings.Contains(statement, resume) {
			open = true
		}
	}
	return open
}

func writesOpen(r *cutRestore) bool {
	cluster := r.cluster
	if wrapped, ok := cluster.(*failingReplace); ok {
		cluster = wrapped.InPlaceCluster
	}
	switch adapter := cluster.(type) {
	case *K8sBackupAdapter:
		live := r.mock.CRDs[r.key]
		if live == nil {
			return true
		}
		_, held := k8s.WithoutRestoreClosed(live)
		return !held
	case *MySQLBackupAdapter:
		live := r.mock.CRDs[r.key]
		// A rebuilt cluster still shut (EXC-1293) is not a stopped database: shutUnderActive looks at it.
		return live == nil || k8s.ShutForRestore(live) || (!k8s.RestoreStoppedWrites(live) && live.GetAnnotations()["moco.cybozu.com/clustering-stopped"] == "")
	case *DockerBackupAdapter:
		var sent []string
		for _, call := range adapter.docker.(*faultyPostgresHost).stdin {
			sent = append(sent, string(call.body))
		}
		// A rebuilt server never had the stop: it was made on the original.
		return !r.present() || !r.intact() || lastOf(sent, addRejectEdit, reopenHBASQL)
	case *HostMySQLBackupAdapter:
		return !r.present() || !r.intact() || lastOf(adapter.docker.(*faultyMySQLHost).stdin, "super_read_only = ON", "read_only = OFF")
	}
	return false
}

func recoveryPass(r *cutRestore) {
	s := NewProvisioningService(r.world.instances, nil, nil)
	s.SetRestoreWriteResumer(r.cluster.ResumeWrites)
	s.RecoverInterruptedInPlaceRestores(context.Background())
}

func requireOpenOrSaid(t *testing.T, r *cutRestore, hit string) {
	t.Helper()
	row := r.row(t)
	if writesOpen(r) {
		return
	}
	if !writesStoppedOn(row) {
		t.Errorf("cut at %s: writes are stopped and nothing on record will open them", hit)
	}
	if row.Status == string(domain.StatusActive) {
		t.Errorf("cut at %s: the project reads running over a database that refuses writes", hit)
	}
}

func requireOpenAfterTheRecoveryPass(t *testing.T, r *cutRestore, hit string) {
	t.Helper()
	recoveryPass(r)
	row := r.row(t)
	if !writesOpen(r) || writesStoppedOn(row) {
		t.Errorf("cut at %s: after the recovery pass writes open=%v, record %q", hit, writesOpen(r), row.RollbackLog)
	}
	if row.Status == string(domain.StatusActive) && stillShut(r) {
		t.Errorf("cut at %s: the project reads running over a cluster that is still shut", hit)
	}
	if row.FailureReason == RestoreWritesStillStopped {
		t.Errorf("cut at %s: opened, and the project still says it is not", hit)
	}
}

// stillShut says the cluster is one a restore rebuilt and has not admitted anyone to (EXC-1293).
func stillShut(r *cutRestore) bool {
	if r.mock == nil {
		return false
	}
	live := r.mock.CRDs[r.key]
	return live != nil && k8s.ShutForRestore(live)
}

type walkVariant struct{ lasting, killed bool }

func TestWriteStop_NoCutLeavesAQuietlyReadOnlyDatabase(t *testing.T) {
	variants := map[string]walkVariant{
		"once": {}, "unreachable": {lasting: true}, "server killed": {lasting: true, killed: true},
	}
	for kind, build := range cutKinds() {
		for name, variant := range variants {
			t.Run(kind+"/"+name, func(t *testing.T) { walkEveryCut(t, build, variant) })
		}
	}
}

func walkEveryCut(t *testing.T, build func(*testing.T) *cutRestore, variant walkVariant) {
	control := build(t)
	if err := control.run(); err != nil || !writesOpen(control) {
		t.Fatalf("control: %v, writes open %v", err, writesOpen(control))
	}
	for n := 1; n <= control.seen; n++ {
		r := build(t)
		r.at, r.lasting = n, variant.lasting
		_ = r.run()
		hit := r.hit
		r.at = 0
		if variant.killed {
			leftByADeadProcess(t, r)
		} else {
			requireOpenOrSaid(t, r, hit)
		}
		requireOpenAfterTheRecoveryPass(t, r, hit)
	}
}

// leftByADeadProcess is the row a process leaves that stopped where it was:
// still replacing, its record of the stop as far as it got.
func leftByADeadProcess(t *testing.T, r *cutRestore) {
	t.Helper()
	if writesOpen(r) {
		return
	}
	row := r.row(t)
	row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepReplacing
	// The answer of the run is one a dead process never wrote.
	row.FailureReason = ""
	if err := r.world.instances.Update(row); err != nil {
		t.Fatal(err)
	}
}

func TestWriteStop_ADeletionOrAPauseMeanwhileStillOpensWrites(t *testing.T) {
	for _, status := range []domain.ProvisioningStage{domain.StatusPendingDeletion, domain.StatusPaused, domain.StatusDeleting, domain.StatusActive} {
		t.Run(string(status), func(t *testing.T) {
			w := deadWithWritesStopped(t)
			row := stopRowOf(t, w)
			row.Status, row.CurrentStep = string(status), ""
			if err := w.instances.Update(row); err != nil {
				t.Fatal(err)
			}

			recoveryOf(w, nil).RecoverInterruptedInPlaceRestores(context.Background())

			// A row being deleted takes no more writes; it goes with its project.
			if status == domain.StatusDeleting {
				if w.stopped {
					t.Error("writes were not opened")
				}
				return
			}
			assertWritesBack(t, w)
			if got := stopRowOf(t, w).Status; got != string(status) {
				t.Errorf("status = %s", got)
			}
		})
	}
}

func TestWriteStop_AReleaseThatFailsStopsTheProjectAndSaysSo(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{notReplaced(errInjectedStop)}
	w.resumeErrs = []error{errInjectedStop}

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

	if err == nil || !strings.Contains(err.Error(), RestoreWritesStillStopped) {
		t.Fatalf("answer = %v", err)
	}
	row := stopRowOf(t, w)
	if row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped || row.FailureReason != RestoreWritesStillStopped {
		t.Fatalf("row = %s %s %q", row.Status, row.CurrentStep, row.FailureReason)
	}
	w.calls = nil
	recoveryOf(w, nil).RecoverInterruptedInPlaceRestores(context.Background())
	assertWritesBack(t, w)
	if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) || row.FailureReason != "" {
		t.Errorf("after the pass: %s %q", row.Status, row.FailureReason)
	}
}

// A primary that cannot be asked: MOCO gets the cluster back, so that it can
// fail over, and the reopening stays unproven until a later read says so.
func TestWriteStop_MOCOIsNeverLeftStoppedByAFailedReopening(t *testing.T) {
	stopped := k8s.WithClusteringStopped(mocoWithStatus())

	handed, changed := k8s.WithClusteringHandedBack(stopped)

	if !changed || handed.GetAnnotations()["moco.cybozu.com/clustering-stopped"] != "" || !k8s.RestoreStoppedWrites(handed) {
		t.Errorf("annotations = %v", handed.GetAnnotations())
	}
}

func mocoWithStatus() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{"kind": "MySQLCluster", "spec": map[string]interface{}{}}}
}
