package service

import (
	"context"
	"errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	pausedScheduleKey = rotNamespace + "/" + rotProject + "-postgres-backup"
	hibernatedBackup  = "cannot backup a hibernated cluster"
)

func (h *rotationHarness) seedSchedule(t *testing.T, status string) {
	t.Helper()
	inst, err := h.store.FindByProjectID(rotProject)
	if err != nil || inst == nil {
		t.Fatalf("project: %v", err)
	}
	inst.Status = status
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	backup, err := k8s.BuildScheduledBackup(domain.NewInfraNames(rotProject), rotNamespace, "0 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	h.kube.CRDs[pausedScheduleKey] = backup
}

func (h *rotationHarness) scheduleSuspended() bool {
	suspended, _, _ := unstructured.NestedBool(h.kube.CRDs[pausedScheduleKey].Object, "spec", "suspend")
	return suspended
}

func (h *rotationHarness) seedFailedBackup(name, message string) {
	backup := k8s.BuildManualBackup(domain.NewInfraNames(rotProject), rotNamespace, name)
	_ = unstructured.SetNestedField(backup.Object, "failed", "status", "phase")
	_ = unstructured.SetNestedField(backup.Object, message, "status", "error")
	h.kube.CRDs[rotNamespace+"/"+name] = backup
}

// EXC-758: projects paused before pause learned to suspend the schedule are
// fixed at startup.
func TestReconcilePausedBackups_SuspendsThePausedProjectsSchedule(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, string(domain.StatusPaused))

	report := h.svc.ReconcilePausedBackups(context.Background())
	if len(report.Failed) != 0 {
		t.Fatalf("failed: %v", report.Failed)
	}
	if !h.scheduleSuspended() {
		t.Fatal("a paused project's nightly backup still fires")
	}
}

func TestReconcilePausedBackups_LeavesARunningProjectsScheduleAlone(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, "ACTIVE")

	h.svc.ReconcilePausedBackups(context.Background())
	if h.scheduleSuspended() {
		t.Fatal("a running project's backups were suspended")
	}
}

func TestReconcilePausedBackups_ClearsOnlyTheHibernatedFailures(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, string(domain.StatusPaused))
	h.seedFailedBackup("night-1", hibernatedBackup)
	h.seedFailedBackup("night-2", hibernatedBackup)
	h.seedFailedBackup("store-down", "bucket unreachable")

	report := h.svc.ReconcilePausedBackups(context.Background())
	if report.Cleared != 2 {
		t.Fatalf("cleared %d, want 2", report.Cleared)
	}
	if h.kube.CRDs[rotNamespace+"/night-1"] != nil || h.kube.CRDs[rotNamespace+"/night-2"] != nil {
		t.Fatal("a hibernated failure was kept")
	}
	if h.kube.CRDs[rotNamespace+"/store-down"] == nil {
		t.Fatal("a failure with another cause was deleted")
	}
}

// A project the platform has no cluster for yet is not an error.
func TestReconcilePausedBackups_NothingToDoOnSingleHost(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.k8sClient = nil
	if report := h.svc.ReconcilePausedBackups(context.Background()); len(report.Failed) != 0 || report.Cleared != 0 {
		t.Fatalf("report = %+v", report)
	}
}

func (h *rotationHarness) seedCluster(hibernated bool) {
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": rotProject + "-postgres", "namespace": rotNamespace},
	}}
	if hibernated {
		cluster.SetAnnotations(map[string]string{"cnpg.io/hibernation": "on"})
	}
	h.kube.CRDs[rotNamespace+"/"+rotProject+"-postgres"] = cluster
}

// A suspend that outlived its pause (failed pause, manual un-hibernate, a
// resume fixed by hand) must not keep a running project's backups off.
func TestReconcilePausedBackups_ResumesTheScheduleOfARunningProject(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, "ACTIVE")
	h.seedCluster(false)
	if err := k8s.SetScheduledBackupSuspended(context.Background(), h.kube, rotNamespace, rotProject, true); err != nil {
		t.Fatal(err)
	}

	report := h.svc.ReconcilePausedBackups(context.Background())
	if len(report.Failed) != 0 {
		t.Fatalf("failed: %v", report.Failed)
	}
	if h.scheduleSuspended() {
		t.Fatal("a running, un-hibernated project kept its backups off")
	}
}

func TestReconcilePausedBackups_KeepsTheScheduleOffWhileTheClusterIsHibernated(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, "ACTIVE")
	h.seedCluster(true)
	if err := k8s.SetScheduledBackupSuspended(context.Background(), h.kube, rotNamespace, rotProject, true); err != nil {
		t.Fatal(err)
	}

	h.svc.ReconcilePausedBackups(context.Background())
	if !h.scheduleSuspended() {
		t.Fatal("backups were turned on against a hibernated cluster")
	}
}

// The list is read once; a resume that finishes during the pass must not be
// undone by the stale PAUSED row it started from.
func TestReconcilePausedBackups_RereadsTheProjectBeforeSuspending(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, "ACTIVE")
	h.seedCluster(false)
	stale, err := h.store.FindByProjectID(rotProject)
	if err != nil {
		t.Fatal(err)
	}
	stale.Status = string(domain.StatusPaused)

	if err := h.svc.reconcileBackupsOf(context.Background(), stale, &PausedBackupsReport{}); err != nil {
		t.Fatal(err)
	}
	if h.scheduleSuspended() {
		t.Fatal("a stale PAUSED row suspended the backups of a running project")
	}
}

// listFailsClient fails the reads the reconcile makes of the cluster.
type listFailsClient struct {
	*k8s.MockClient
	failList bool
	failGet  bool
}

func (c *listFailsClient) ListCRDs(ctx context.Context, gvr schema.GroupVersionResource, ns string) ([]*unstructured.Unstructured, error) {
	if c.failList {
		return nil, errors.New("api unavailable")
	}
	return c.MockClient.ListCRDs(ctx, gvr, ns)
}

func (c *listFailsClient) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if c.failGet {
		return nil, errors.New("api unavailable")
	}
	return c.MockClient.GetCRD(ctx, gvr, ns, name)
}

func TestReconcilePausedBackups_ReportsAnUnreadableSchedule(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, string(domain.StatusPaused))
	h.svc.k8sClient = &listFailsClient{MockClient: h.kube, failList: true}

	report := h.svc.ReconcilePausedBackups(context.Background())
	if len(report.Failed) != 1 {
		t.Fatalf("failed = %v, want the one project", report.Failed)
	}
	h.svc.logPausedBackups(report)
}

func TestReconcilePausedBackups_AnUnreadableClusterIsAFailureNotAGuess(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, "ACTIVE")
	if err := k8s.SetScheduledBackupSuspended(context.Background(), h.kube, rotNamespace, rotProject, true); err != nil {
		t.Fatal(err)
	}
	h.svc.k8sClient = &listFailsClient{MockClient: h.kube, failGet: true}

	report := h.svc.ReconcilePausedBackups(context.Background())
	if len(report.Failed) != 1 {
		t.Fatalf("failed = %v, want the one project", report.Failed)
	}
	if !h.scheduleSuspended() {
		t.Fatal("backups were turned on without knowing the cluster's state")
	}
}

func TestReconcilePausedBackups_ReportsAFailedScheduleUpdate(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, string(domain.StatusPaused))
	h.kube.UpdateCRDError = errors.New("forbidden")

	if report := h.svc.ReconcilePausedBackups(context.Background()); len(report.Failed) != 1 {
		t.Fatalf("failed = %v, want the one project", report.Failed)
	}
}

func TestReconcilePausedBackups_SkipsAProjectDeletedDuringThePass(t *testing.T) {
	h := newRotationHarness(t)
	gone := &domain.DatabaseInstance{ProjectID: "gone", Namespace: "ns-gone", DBType: domain.PostgreSQL}
	if err := h.svc.reconcileBackupsOf(context.Background(), gone, &PausedBackupsReport{}); err != nil {
		t.Fatalf("a vanished project is not an error: %v", err)
	}
}

func TestLogPausedBackups_ReportsWhatItDid(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.logPausedBackups(PausedBackupsReport{Suspended: 1, Resumed: 2, Cleared: 3, Failed: []error{errors.New("x")}})
}

// EXC-994: a serverless database asleep in the warm pool stays ACTIVE but its
// Postgres is stopped by the fence; turning its backups on would only fail.
func TestReconcilePausedBackups_KeepsTheScheduleOffWhileTheClusterIsFenced(t *testing.T) {
	h := newRotationHarness(t)
	h.seedSchedule(t, "ACTIVE")
	h.seedCluster(false)
	h.kube.CRDs[rotNamespace+"/"+rotProject+"-postgres"].SetAnnotations(map[string]string{k8s.FencedInstancesAnnotation: `["*"]`})
	h.kube.CRDs[rotNamespace+"/"+rotProject+"-postgres"].SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	if err := k8s.SetScheduledBackupSuspended(context.Background(), h.kube, rotNamespace, rotProject, true); err != nil {
		t.Fatal(err)
	}

	h.svc.ReconcilePausedBackups(context.Background())
	if !h.scheduleSuspended() {
		t.Fatal("backups were turned on against a fenced cluster")
	}
}

// A project being deleted whose namespace is confirmed gone is left alone: listing its backups answers Forbidden for
// ever. Anything short of that confirmation, and a live project, keeps its failure in the report.
func TestReconcilePausedBackups_LeavesADeletedProjectWhoseNamespaceIsGoneAlone(t *testing.T) {
	cases := map[string]struct {
		status  string
		arrange func(h *rotationHarness)
		failed  int
	}{
		"being deleted, namespace gone":         {string(domain.StatusDeleting), func(h *rotationHarness) { h.kube.Namespaces = map[string]bool{} }, 0},
		"being deleted, namespace there":        {string(domain.StatusDeleting), func(h *rotationHarness) { h.kube.Namespaces = map[string]bool{rotNamespace: true} }, 1},
		"being deleted, lookup forbidden":       {string(domain.StatusDeleting), func(h *rotationHarness) { h.kube.NamespaceExistsError = errNamespaceForbidden }, 1},
		"live project, namespace gone":          {string(domain.StatusActive), func(h *rotationHarness) { h.kube.Namespaces = map[string]bool{} }, 1},
		"awaiting backup purge, namespace gone": {string(domain.StatusBackupsPendingDelete), func(h *rotationHarness) { h.kube.Namespaces = map[string]bool{} }, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newRotationHarness(t)
			h.seedSchedule(t, tc.status)
			tc.arrange(h)
			h.svc.k8sClient = &listFailsClient{MockClient: h.kube, failList: true, failGet: true}
			if report := h.svc.ReconcilePausedBackups(context.Background()); len(report.Failed) != tc.failed {
				t.Fatalf("failed = %v, want %d", report.Failed, tc.failed)
			}
		})
	}
}
