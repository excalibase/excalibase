package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

func droppedTheSlot(commands []string) bool {
	for _, command := range commands {
		if strings.Contains(command, "pg_drop_replication_slot") && strings.Contains(command, "cdc_documentdb") {
			return true
		}
	}
	return false
}

// With the feature turned off, the reconcile stops every document watcher and
// drops its slot, so no slot holds WAL for a watcher that will not come back.
func TestTurningTheFeatureOffRemovesAClustersDocumentWatcher(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{setUp: true})
	if err := h.svc.RestartReplication(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	h.svc.SetFeatures(features.NewStatic())
	report := h.svc.ReconcileDocumentWatchers(context.Background())
	if report.Removed != 1 || len(report.Failed) != 0 {
		t.Fatalf("report %+v", report)
	}
	if _, running := h.kube.HelmReleases[inst.Namespace+"/"+documentWatcherRelease]; running {
		t.Fatal("the document watcher still runs with the feature off")
	}
	if _, rows := h.kube.HelmReleases[inst.Namespace+"/excalibase-watcher"]; !rows {
		t.Fatal("the row watcher was removed too")
	}
	if !droppedTheSlot(h.kube.ExecCommands) {
		t.Fatalf("the slot was kept: %v", h.kube.ExecCommands)
	}
}

func TestTurningTheFeatureOffRemovesASingleHostDocumentWatcher(t *testing.T) {
	h, docker := singleHostDocuments(t, documentDBAnswers{setUp: true}, false)
	inst := singleHostDocumentProject(t, h)
	report := h.svc.ReconcileDocumentWatchers(context.Background())
	if report.Removed != 1 || len(report.Failed) != 0 {
		t.Fatalf("report %+v", report)
	}
	if docker.index("remove:"+provisioner.DocumentWatcherContainerName(inst.ProjectID)) < 0 || !droppedTheSlot(dockerCommands(docker)) {
		t.Fatalf("calls %v", docker.calls)
	}
}

// With the feature on, the reconcile leaves every watcher where it is.
func TestWithTheFeatureOnTheReconcileChangesNothing(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{setUp: true})
	if err := h.svc.RestartReplication(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	report := h.svc.ReconcileDocumentWatchers(context.Background())
	if report.Removed != 0 || len(h.kube.HelmReleases) != 2 || droppedTheSlot(h.kube.ExecCommands) {
		t.Fatalf("report %+v releases %v", report, h.kube.HelmReleases)
	}
}

func TestTheReconcileLeavesAProjectWithoutDocumentsAlone(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{setUp: true})
	inst.DocumentDB = false
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	h.svc.SetFeatures(features.NewStatic())
	report := h.svc.ReconcileDocumentWatchers(context.Background())
	if report.Removed != 0 || len(h.kube.Calls) != 0 && strings.Contains(strings.Join(h.kube.Calls, ","), "UninstallHelmChart") {
		t.Fatalf("report %+v calls %v", report, h.kube.Calls)
	}
}

// The leader's reconcile pass is what runs the removal.
func TestTheLeadersReconcilePassRemovesDocumentWatchersWithTheFeatureOff(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{setUp: true})
	if err := h.svc.RestartReplication(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	h.svc.SetFeatures(features.NewStatic())
	h.svc.RunRoleReconcile(context.Background(), reconcileLeader{leads: true})
	if _, running := h.kube.HelmReleases[inst.Namespace+"/"+documentWatcherRelease]; running {
		t.Fatal("the leader's pass left the document watcher running")
	}
}

// A paused project has no database to drop a slot in; its resume does not start the watcher.
func TestTheReconcileLeavesAPausedProjectAlone(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{setUp: true})
	inst.Status = string(domain.StatusPaused)
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	h.svc.SetFeatures(features.NewStatic())
	report := h.svc.ReconcileDocumentWatchers(context.Background())
	if report.Removed != 0 || len(report.Failed) != 0 || len(h.kube.ExecCommands) != 0 {
		t.Fatalf("report %+v execs %v", report, h.kube.ExecCommands)
	}
}

// A project with an operation in flight is left to the next pass, not failed.
func TestTheReconcileWaitsForAProjectOperationInFlight(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{setUp: true})
	if err := h.svc.RestartReplication(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	release, claimed, err := h.svc.claimer().Claim(context.Background(), inst.ProjectID, OperationPause)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %t", err, claimed)
	}
	defer release()
	h.svc.SetFeatures(features.NewStatic())
	report := h.svc.ReconcileDocumentWatchers(context.Background())
	if report.Removed != 0 || len(report.Failed) != 0 {
		t.Fatalf("report %+v", report)
	}
	if _, running := h.kube.HelmReleases[inst.Namespace+"/"+documentWatcherRelease]; !running {
		t.Fatal("removed the watcher of a project mid-operation")
	}
}
