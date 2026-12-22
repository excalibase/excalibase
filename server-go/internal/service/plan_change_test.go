package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// setupPlanChangeTest is a one-copy FREE database in an org that moved to STANDARD.
func setupPlanChangeTest(t *testing.T) (*ProvisioningService, *k8s.MockClient) {
	t.Helper()
	svc, _, mock := setupClusterChangeTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	return svc, mock
}

func assertUntouched(t *testing.T, mock *k8s.MockClient) {
	t.Helper()
	if got := clusterField(t, opsCluster(t, mock), "resources", "limits", "memory"); got != "512Mi" {
		t.Errorf("memory = %s: the database was resized", got)
	}
}

func assertMoved(t *testing.T, svc *ProvisioningService, mock *k8s.MockClient) {
	t.Helper()
	if got := clusterField(t, opsCluster(t, mock), "resources", "limits", "memory"); got != "4Gi" {
		t.Errorf("memory = %s, want the STANDARD plan's", got)
	}
	if inst, _ := svc.store.FindByProjectID(testOpsDB); inst.Tier != domain.Standard {
		t.Errorf("tier = %s", inst.Tier)
	}
}

func plannedChange(t *testing.T, mock *k8s.MockClient) *k8s.PlanChange {
	t.Helper()
	change, ok := k8s.ReadPlanChange(opsCluster(t, mock))
	if !ok {
		return nil
	}
	return change
}

func TestApplyOrgTier_OneCopyRestartNeedsAccept(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard)
	if !errors.Is(err, ErrRestartNotAccepted) {
		t.Fatalf("err = %v, want ErrRestartNotAccepted", err)
	}
	assertUntouched(t, mock)
	if err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart); err != nil {
		t.Fatalf("accepted: %v", err)
	}
	assertMoved(t, svc, mock)
}

func TestApplyOrgTier_ThreeCopiesNeedNoAccept(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	seedCluster(t, mock, config.TierConfig{Instances: 3, StorageSize: "2Gi", Memory: "512Mi", CPU: "0.5"}, nil)
	three := 3
	inst, _ := svc.store.FindByProjectID(testOpsDB)
	inst.Copies = &three
	if err := svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard); errors.Is(err, ErrRestartNotAccepted) {
		t.Fatalf("a database with copies switches over and needs no accept: %v", err)
	}
}

func TestClusterSettingsSayWhetherThePlanChangeRestarts(t *testing.T) {
	svc, _ := setupPlanChangeTest(t)
	got, err := svc.ClusterSettings(context.Background(), testOpsDB)
	if err != nil || !got.PlanChangeRestarts {
		t.Fatalf("before: %+v %v", got, err)
	}
	if err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart); err != nil {
		t.Fatal(err)
	}
	if got, err = svc.ClusterSettings(context.Background(), testOpsDB); err != nil || got.PlanChangeRestarts {
		t.Fatalf("after: %+v %v", got, err)
	}
}

func TestScheduleTierChange_RunsAtThePickedTimeAndNotBefore(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	if err := svc.ScheduleTierChange(context.Background(), testOpsDB, domain.Standard, at); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	assertUntouched(t, mock)
	got, err := svc.ClusterSettings(context.Background(), testOpsDB)
	if err != nil || got.ScheduledPlanChange == nil || !got.ScheduledPlanChange.At.Equal(at) || got.ScheduledPlanChange.Tier != domain.Standard {
		t.Fatalf("settings = %+v %v", got, err)
	}
	svc.RunDuePlanChanges(context.Background(), at.Add(-time.Second))
	assertUntouched(t, mock)
	svc.RunDuePlanChanges(context.Background(), at.Add(time.Second))
	assertMoved(t, svc, mock)
	if change := plannedChange(t, mock); change != nil {
		t.Errorf("the note stayed after the change: %+v", change)
	}
}

func TestScheduleTierChange_Refusals(t *testing.T) {
	soon := time.Now().UTC().Add(time.Hour)
	cases := []struct {
		name string
		tier domain.TierType
		at   time.Time
		want error
	}{
		{"a time in the past", domain.Standard, time.Now().Add(-time.Minute), ErrPlanChangeTime},
		{"a time too far ahead", domain.Standard, time.Now().Add(31 * 24 * time.Hour), ErrPlanChangeTime},
		{"a plan that is not the organization's", domain.Enterprise, soon, ErrTierNotOrgPlan},
	}
	for _, tc := range cases {
		svc, mock := setupPlanChangeTest(t)
		if err := svc.ScheduleTierChange(context.Background(), testOpsDB, tc.tier, tc.at); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
		if plannedChange(t, mock) != nil {
			t.Errorf("%s: a refused time was noted", tc.name)
		}
	}
}

func TestCancelScheduledTierChange(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	at := time.Now().UTC().Add(time.Hour)
	if err := svc.ScheduleTierChange(context.Background(), testOpsDB, domain.Standard, at); err != nil {
		t.Fatal(err)
	}
	if err := svc.CancelScheduledTierChange(context.Background(), testOpsDB); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	svc.RunDuePlanChanges(context.Background(), at.Add(time.Second))
	assertUntouched(t, mock)
}

// A cancel that lands after the runner read the list still wins.
func TestScheduledChangeIsRecheckedUnderTheProjectLease(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	at := time.Now().UTC().Add(time.Hour)
	if err := svc.ScheduleTierChange(context.Background(), testOpsDB, domain.Standard, at); err != nil {
		t.Fatal(err)
	}
	stale := *plannedChange(t, mock)
	if err := svc.CancelScheduledTierChange(context.Background(), testOpsDB); err != nil {
		t.Fatal(err)
	}
	err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, stillPlanned(stale))
	if !errors.Is(err, errPlanChangeGone) {
		t.Fatalf("err = %v, want errPlanChangeGone", err)
	}
	assertUntouched(t, mock)
}

func TestCancelIsRefusedWhileTheChangeRuns(t *testing.T) {
	svc, _ := setupPlanChangeTest(t)
	release, claimed, err := svc.claimer().Claim(context.Background(), testOpsDB, OperationTierChange)
	if err != nil || !claimed {
		t.Fatal(claimed, err)
	}
	defer release()
	if err := svc.CancelScheduledTierChange(context.Background(), testOpsDB); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("err = %v", err)
	}
}

// A change that cannot be made is tried again, and given up one hour after its
// time, so a database never restarts long after the time the customer picked.
func TestScheduledChangeRetriesThenGivesUp(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	at := time.Now().UTC().Add(time.Hour)
	if err := svc.ScheduleTierChange(context.Background(), testOpsDB, domain.Standard, at); err != nil {
		t.Fatal(err)
	}
	full := mock.Capacity
	mock.Capacity = fullNodes()
	svc.RunDuePlanChanges(context.Background(), at.Add(time.Minute))
	if change := plannedChange(t, mock); change == nil || change.Missed {
		t.Fatalf("after one failure the change must still be planned: %+v", change)
	}
	mock.Capacity = full
	svc.RunDuePlanChanges(context.Background(), at.Add(61*time.Minute))
	assertUntouched(t, mock)
	change := plannedChange(t, mock)
	if change == nil || !change.Missed {
		t.Fatalf("want the change marked as not made: %+v", change)
	}
	svc.RunDuePlanChanges(context.Background(), at.Add(62*time.Minute))
	assertUntouched(t, mock)
}

func TestReconcileSmartShutdownShortensOlderClusters(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	cluster := opsCluster(t, mock)
	cluster.Object["spec"].(map[string]interface{})["smartShutdownTimeout"] = int64(180)
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	if report := svc.ReconcileSmartShutdown(context.Background()); report.Updated != 1 || len(report.Failed) != 0 {
		t.Fatalf("report = %+v", report)
	}
	if got := opsCluster(t, mock).Object["spec"].(map[string]interface{})["smartShutdownTimeout"]; got != int64(15) {
		t.Errorf("smartShutdownTimeout = %v", got)
	}
	if report := svc.ReconcileSmartShutdown(context.Background()); report.Updated != 0 {
		t.Errorf("second pass: %+v", report)
	}
}

func TestRestartRefusalTextIsPlain(t *testing.T) {
	for _, word := range []string{"node", "namespace", "CloudNativePG", "pod", "cluster"} {
		if strings.Contains(ErrRestartNotAccepted.Error(), word) {
			t.Errorf("customer text names %q: %s", word, ErrRestartNotAccepted)
		}
	}
}

// A change that was rolled back because it could not be recorded stays planned.
func TestPlannedChangeSurvivesARecordThatFails(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	at := time.Now().UTC().Add(time.Hour)
	if err := svc.ScheduleTierChange(context.Background(), testOpsDB, domain.Standard, at); err != nil {
		t.Fatal(err)
	}
	working := svc.store
	svc.store = failingStatusStore{working.(*storage.FileSystemStore)}
	svc.RunDuePlanChanges(context.Background(), at.Add(time.Second))
	svc.store = working
	assertUntouched(t, mock)
	if change := plannedChange(t, mock); change == nil || change.Missed {
		t.Fatalf("the planned change was lost: %+v", change)
	}
}

func TestPlanChangesRunOnlyOnTheLeader(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	due := k8s.WithPlanChange(opsCluster(t, mock), &k8s.PlanChange{ProjectID: testOpsDB, Tier: string(domain.Standard), At: time.Now().Add(-time.Minute)})
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, due); err != nil {
		t.Fatal(err)
	}
	stop := svc.StartPlanChanges(context.Background(), reconcileLeader{leads: false}, time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	stop()
	assertUntouched(t, mock)
	stop = svc.StartPlanChanges(context.Background(), reconcileLeader{leads: true}, time.Millisecond)
	defer stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if inst, _ := svc.store.FindByProjectID(testOpsDB); inst.Tier == domain.Standard {
			return
		}
	}
	t.Fatal("the leader never made the planned change")
}

func TestRoleReconcileShortensSmartShutdown(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	cluster := opsCluster(t, mock)
	cluster.Object["spec"].(map[string]interface{})["smartShutdownTimeout"] = int64(180)
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	svc.RunRoleReconcile(context.Background(), reconcileLeader{leads: true})
	if got := opsCluster(t, mock).Object["spec"].(map[string]interface{})["smartShutdownTimeout"]; got != int64(15) {
		t.Errorf("smartShutdownTimeout = %v", got)
	}
}

// namespacedKube answers as the cluster does for provisioning: it may list
// database clusters inside a project's namespace and nowhere else (EXC-910,
// EXC-1148). A list across all namespaces is refused.
type namespacedKube struct {
	*k8s.MockClient
	asked []string
}

func (n *namespacedKube) ListCRDs(ctx context.Context, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error) {
	n.asked = append(n.asked, namespace)
	if namespace == "" {
		return nil, apierrors.NewForbidden(schema.GroupResource{Group: gvr.Group, Resource: gvr.Resource}, "", errors.New("cannot list at the cluster scope"))
	}
	return n.MockClient.ListCRDs(ctx, gvr, namespace)
}

// EXC-1148: the pass lists clusters one project namespace at a time. With the
// cluster-wide list it used, every pass was refused and no planned change ran.
func TestPlannedChangesRunWhereOnlyNamespacedListsAreAllowed(t *testing.T) {
	svc, mock := setupPlanChangeTest(t)
	kube := &namespacedKube{MockClient: mock}
	svc.k8sClient = kube
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	if err := svc.ScheduleTierChange(context.Background(), testOpsDB, domain.Standard, at); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	svc.RunDuePlanChanges(context.Background(), at.Add(time.Second))
	assertMoved(t, svc, mock)
	for _, namespace := range kube.asked {
		if namespace == "" {
			t.Fatalf("listed clusters across all namespaces: %v", kube.asked)
		}
	}
	if len(kube.asked) == 0 {
		t.Fatal("never listed clusters")
	}
}

// unreadableKube refuses the list of the namespaces it names.
type unreadableKube struct {
	*k8s.MockClient
	refused map[string]bool
}

func (u *unreadableKube) ListCRDs(ctx context.Context, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error) {
	if u.refused[namespace] {
		return nil, errors.New("namespace not readable")
	}
	return u.MockClient.ListCRDs(ctx, gvr, namespace)
}

// A namespace that cannot be read does not stop the planned changes in the others.
func TestPlannedChangesRunPastAnUnreadableNamespace(t *testing.T) {
	svc, store, mock := func() (*ProvisioningService, *storage.FileSystemStore, *k8s.MockClient) {
		s, m := setupPlanChangeTest(t)
		return s, s.store.(*storage.FileSystemStore), m
	}()
	refused := map[string]bool{}
	for i := 0; i < 20; i++ {
		namespace := fmt.Sprintf("org1-broken-%d", i)
		refused[namespace] = true
		if err := store.Create(&domain.DatabaseInstance{
			ProjectID: fmt.Sprintf("broken-%d", i), OrgID: "org1", Namespace: namespace,
			DBType: domain.PostgreSQL, Tier: domain.Free, Status: "ACTIVE",
		}); err != nil {
			t.Fatal(err)
		}
	}
	svc.k8sClient = &unreadableKube{MockClient: mock, refused: refused}
	at := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	if err := svc.ScheduleTierChange(context.Background(), testOpsDB, domain.Standard, at); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	svc.RunDuePlanChanges(context.Background(), at.Add(time.Second))
	assertMoved(t, svc, mock)
}
