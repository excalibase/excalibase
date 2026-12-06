package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// replicaStoreSpy wraps the store to fail a read of one project, hide it, or count status-pinned writes.
type replicaStoreSpy struct {
	storage.InstanceStore
	failFind  string
	hide      string
	findErr   error
	pinned    []string
	pinnedErr error
	mu        sync.Mutex
}

func (s *replicaStoreSpy) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if id == s.failFind {
		return nil, s.findErr
	}
	if id == s.hide {
		return nil, nil
	}
	return s.InstanceStore.FindByProjectID(id)
}

func (s *replicaStoreSpy) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	s.mu.Lock()
	s.pinned = append(s.pinned, expected)
	s.mu.Unlock()
	if s.pinnedErr != nil {
		return s.pinnedErr
	}
	return s.InstanceStore.UpdateIfStatus(inst, expected)
}

// pinnedWrites is a copy of the statuses the writes were pinned to, safe while a build still runs.
func (s *replicaStoreSpy) pinnedWrites() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.pinned...)
}

// EXC-956 review M2: a store that cannot read the source must not read as "the source is gone".
func TestRemoveReplicaAccess_AStoreThatCannotReadTheSourceIsAnErrorAndAGoneSourceIsNot(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	spy := &replicaStoreSpy{InstanceStore: svc.store, failFind: replicaSrcID, findErr: errors.New("store down")}
	svc.store = spy
	if err := svc.removeReplicaAccess(context.Background(), replica); err == nil || !strings.Contains(err.Error(), "store down") {
		t.Fatalf("a store failure was swallowed: %v", err)
	}
	if len(kube.ReplicaAccess) != 1 {
		t.Fatalf("access %v", kube.ReplicaAccess)
	}
	spy.failFind, spy.hide = "", replicaSrcID
	if err := svc.removeReplicaAccess(context.Background(), replica); err != nil {
		t.Fatalf("a source that is gone took its access with it: %v", err)
	}
}

// EXC-956 review L6: a replica id that cannot name a login builds nothing and undoes nothing.
func TestKubernetesReplicaBuild_ABadReplicaIdUndoesNothingAndReservesNothing(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	reserver := &recordingReserver{}
	svc.SetBudgetReserver(reserver)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	bad := &domain.DatabaseInstance{ProjectID: "Bad Id", Infra: domain.NewInfraNames("badid"), Namespace: "org1-badid", SourceProjectID: replicaSrcID}
	kube.Calls = nil
	if err := svc.replicaBuilder.BuildReplica(context.Background(), bad, source); err == nil {
		t.Fatal("a replica with a bad id was built")
	}
	for _, call := range kube.Calls {
		if strings.Contains(call, "RemoveReplicaStreamingAccess") || strings.Contains(call, "DeleteNamespace") {
			t.Errorf("an empty spec was undone: %s", call)
		}
	}
	if len(reserver.asked) != 0 {
		t.Errorf("a budget was reserved: %+v", reserver.asked)
	}
}

// EXC-956 review L2: a delete that lands while the build runs is never flipped back.
func TestKubernetesReplicaBuild_ADeleteDuringTheBuildIsNeverFlippedBackToActiveOrFailed(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	stored, _ := svc.store.FindByProjectID(replica.ProjectID)
	stored.Status = string(domain.StatusPendingDeletion)
	if err := svc.store.Update(stored); err != nil {
		t.Fatal(err)
	}
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	builder := svc.replicaBuilder.(*kubeReplicaBuilder)
	if err := builder.activate(context.Background(), replica, source); err == nil {
		t.Fatal("activate went through on a row being deleted")
	}
	svc.buildReplica(context.Background(), &fakeReplicaBuilder{err: errors.New("late failure")}, replica, source)
	after, _ := svc.store.FindByProjectID(replica.ProjectID)
	if after.Status != string(domain.StatusPendingDeletion) || after.FailureReason != "" {
		t.Fatalf("the row is %s %q", after.Status, after.FailureReason)
	}
}

func TestKubernetesReplicaBuild_AFailureIsRecordedOnlyWhileTheRowIsStillBuilding(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	stored, _ := svc.store.FindByProjectID(replica.ProjectID)
	stored.Status = string(domain.StatusProvisioning)
	_ = svc.store.Update(stored)
	spy := &replicaStoreSpy{InstanceStore: svc.store}
	svc.store = spy
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	svc.buildReplica(context.Background(), &fakeReplicaBuilder{err: errors.New("it broke")}, replica, source)
	after, _ := svc.store.FindByProjectID(replica.ProjectID)
	if after.Status != replicaFailed || len(spy.pinnedWrites()) != 1 || spy.pinnedWrites()[0] != string(domain.StatusProvisioning) {
		t.Fatalf("status %s, pinned %v", after.Status, spy.pinnedWrites())
	}
}

// EXC-956 review M4: the wait outlasts the general build limit, keeps the row alive and stops on a delete.
func TestReplicaWait_OutlastsTheGeneralBuildLimitUnlessTheOperatorSetsOne(t *testing.T) {
	svc := &ProvisioningService{}
	if got := (&kubeReplicaBuilder{s: svc}).waitLimit(); got < time.Hour || got <= defaultBuildTimeout {
		t.Errorf("wait limit %s", got)
	}
	svc.buildTimeout = 5 * time.Second
	if got := (&kubeReplicaBuilder{s: svc}).waitLimit(); got != 5*time.Second {
		t.Errorf("an operator's limit was ignored: %s", got)
	}
}

func TestReplicaWait_RefreshesTheRowWhileWaitingAndStopsWhenItIsDeleted(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	stored, _ := svc.store.FindByProjectID(replica.ProjectID)
	stored.Status = string(domain.StatusProvisioning)
	_ = svc.store.Update(stored)
	kube.PodReady = map[string]bool{replica.Namespace + "/" + replica.Infra.PostgresPrimaryPod(): false}
	kube.WildcardPodReady = false
	spy := &replicaStoreSpy{InstanceStore: svc.store}
	svc.store = spy
	builder := &kubeReplicaBuilder{s: svc, pollEvery: time.Millisecond, refreshEvery: time.Millisecond}
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for len(spy.pinnedWrites()) < 3 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		del, _ := svc.store.FindByProjectID(replica.ProjectID)
		del.Status = string(domain.StatusPendingDeletion)
		_ = svc.store.Update(del)
	}()
	err := builder.waitReady(context.Background(), replica)
	if !errors.Is(err, errReplicaBuildEnded) {
		t.Fatalf("err %v", err)
	}
	if got := len(spy.pinnedWrites()); got < 3 {
		t.Errorf("the row was refreshed %d times", got)
	}
}

// EXC-956 review L4 and L5.
func TestCreateReadReplica_ASuspendedCreatorIsRefused(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	guard := suspendedGuardOver(t, source).WithSuspendedUsers(func(context.Context) (map[string]bool, error) {
		return map[string]bool{"u-bad": true}, nil
	})
	svc.SetOrgGuard(guard)
	if _, err := svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "r", OwnerID: "u-bad"}); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("err %v", err)
	}
	if _, err := svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "r", OwnerID: "u-fine"}); err != nil {
		t.Fatalf("an unsuspended creator: %v", err)
	}
}

type admitRefuses struct {
	storage.InstanceStore
	err error
}

func (a admitRefuses) CreateReplicaWithinLimit(*domain.DatabaseInstance, int) error { return a.err }

func TestCreateReadReplica_ABudgetRefusalAtAdmissionKeepsItsNumbers(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	svc.store = admitRefuses{InstanceStore: svc.store, err: &planbudget.Refusal{Dimension: "memory"}}
	_, err := svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "r"})
	var refusal *planbudget.Refusal
	if !errors.As(err, &refusal) || errors.Is(err, ErrProjectStoreUnavailable) {
		t.Fatalf("err %v", err)
	}
	svc.store = admitRefuses{InstanceStore: svc.store.(admitRefuses).InstanceStore, err: errors.New("db down")}
	if _, err := svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "r"}); !errors.Is(err, ErrProjectStoreUnavailable) {
		t.Fatalf("a store failure: %v", err)
	}
}

// EXC-956 review M3 and L3.
func TestASourceWithReplicasRefusesWhatWouldBreakTheirStream(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	for op := range refusedOnSourceWithReplicas {
		release, _ := svc.holdProjectForTest(t, op)
		if release != nil {
			release()
		}
	}
	createReplica(t, svc)
	for _, op := range []ProjectOperation{OperationRestore, OperationMajorUpgrade} {
		_, release, err := svc.holdProject(context.Background(), replicaSrcID, op, requireActive)
		if !errors.Is(err, ErrSourceStreams) {
			t.Errorf("%s: err %v", op, err)
		}
		if release != nil {
			release()
		}
	}
	_, release, err := svc.holdProject(context.Background(), replicaSrcID, OperationTune, requireActive)
	if errors.Is(err, ErrSourceStreams) {
		t.Errorf("a parameter change was refused for the source: %v", err)
	}
	if release != nil {
		release()
	}
}

func (s *ProvisioningService) holdProjectForTest(t *testing.T, op ProjectOperation) (func(), error) {
	t.Helper()
	_, release, err := s.holdProject(context.Background(), replicaSrcID, op, requireActive)
	if err != nil {
		t.Errorf("%s was refused on a source with no replica: %v", op, err)
	}
	return release, err
}

func TestAReplicaAlsoRefusesARetryAndAParameterChange(t *testing.T) {
	for _, op := range []ProjectOperation{OperationRetryFailed, OperationTune} {
		if !refusedOnReplica[op] {
			t.Errorf("%s is not refused on a replica", op)
		}
	}
}

func TestKubernetesReplicaBuild_TheIngressPolicyNamesTheReplicasOwnCluster(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	got, ok := kube.ReplicaAccess[source.Namespace+"/"+replica.ProjectID]
	if !ok || got.ReplicaCluster != replica.Infra.PostgresCluster() {
		t.Fatalf("spec %+v", got)
	}
}

// EXC-956 round 2: a replica still copying can be deleted, and the delete ends the build.
func TestAReplicaStillBuildingCanBeDeletedAndAPrimaryStillCannot(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	stored, _ := svc.store.FindByProjectID(replica.ProjectID)
	stored.Status = string(domain.StatusProvisioning)
	if err := svc.store.Update(stored); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeprovisionWithOptions(context.Background(), replica.ProjectID, DeprovisionOptions{}); err != nil {
		t.Fatalf("a replica that is copying could not be deleted: %v", err)
	}
	after, _ := svc.store.FindByProjectID(replica.ProjectID)
	if after != nil && after.Status != string(domain.StatusDeleting) {
		t.Errorf("the row is %s, want it gone or DELETING", after.Status)
	}
	building := &domain.DatabaseInstance{ProjectID: "proj-building", ProjectName: "b", OrgID: "org1", OwnerID: "u1", Tier: domain.Standard,
		DBType: domain.PostgreSQL, Status: string(domain.StatusProvisioning), UpdatedAt: &domain.FlexTime{Time: time.Now()}, Namespace: "org1-proj-building", Infra: domain.NewInfraNames("proj-building")}
	if err := svc.store.Create(building); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeprovisionWithOptions(context.Background(), building.ProjectID, DeprovisionOptions{}); !errors.Is(err, storage.ErrProjectBusy) {
		t.Fatalf("a primary still building was deletable: %v", err)
	}
}

// EXC-956 round 3: a store that cannot list replicas is not "no replicas" to the restore refusal.
func TestReplicaRestoreRefusal_AStoreThatCannotListIsUnavailableNotNone(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	backups := NewBackupService(flakyReplicaStore{InstanceStore: svc.store, listErr: errors.New("store down")}, nil, t.TempDir(), nil)
	if err := backups.ReplicaRestoreRefusal(source); !errors.Is(err, ErrProjectStoreUnavailable) {
		t.Fatalf("err %v", err)
	}
	healthy := NewBackupService(svc.store, nil, t.TempDir(), nil)
	if err := healthy.ReplicaRestoreRefusal(source); err != nil {
		t.Fatalf("a source with no replica: %v", err)
	}
}

func failedCopyPod(cluster, role, name string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"cnpg.io/cluster": cluster, "cnpg.io/jobRole": role}},
		Status:     corev1.PodStatus{Phase: corev1.PodFailed},
	}
}

// EXC-956 round 3: a single-instance replica is copied by the pgbasebackup job, not the join job.
func TestReplicaWait_FailsFastWhenTheBaseBackupJobKeepsFailing(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	stored, _ := svc.store.FindByProjectID(replica.ProjectID)
	stored.Status = string(domain.StatusProvisioning)
	_ = svc.store.Update(stored)
	kube.WildcardPodReady, kube.ApplyPodSelectors = false, true
	kube.PodReady = map[string]bool{}
	if kube.Pods == nil {
		kube.Pods = map[string][]corev1.Pod{}
	}
	cluster := replica.Infra.PostgresCluster()
	builder := &kubeReplicaBuilder{s: svc, pollEvery: time.Millisecond, refreshEvery: time.Millisecond}
	waitFor := func(timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return builder.waitReady(ctx, replica)
	}
	for name, pods := range map[string][]corev1.Pod{
		"two failed attempts are retried": {failedCopyPod(cluster, "pgbasebackup", "a"), failedCopyPod(cluster, "pgbasebackup", "b")},
		"the join job is another job":     {failedCopyPod(cluster, "join", "a"), failedCopyPod(cluster, "join", "b"), failedCopyPod(cluster, "join", "c")},
		"another cluster's pods":          {failedCopyPod("other", "pgbasebackup", "a"), failedCopyPod("other", "pgbasebackup", "b"), failedCopyPod("other", "pgbasebackup", "c")},
	} {
		kube.Pods[replica.Namespace] = pods
		if err := waitFor(200 * time.Millisecond); errors.Is(err, errReplicaCopyFailed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	kube.Pods[replica.Namespace] = []corev1.Pod{failedCopyPod(cluster, "pgbasebackup", "a"), failedCopyPod(cluster, "pgbasebackup", "b"), failedCopyPod(cluster, "pgbasebackup", "c")}
	if err := waitFor(10 * time.Second); !errors.Is(err, errReplicaCopyFailed) {
		t.Fatalf("err %v", err)
	}
}

func (s *replicaStoreSpy) CreateReplicaWithinLimit(replica *domain.DatabaseInstance, limit int) error {
	return s.InstanceStore.(storage.ReplicaAdmitter).CreateReplicaWithinLimit(replica, limit)
}

func (s *replicaStoreSpy) FindReplicasOf(sourceID string) ([]*domain.DatabaseInstance, error) {
	return s.InstanceStore.(storage.ReplicaReader).FindReplicasOf(sourceID)
}

// EXC-956 round 2: the write that marks the replica running is pinned to the status it read.
func TestKubernetesReplicaBuild_TheRunningStatusIsWrittenOnlyWhileTheRowIsStillBuilding(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	spy := &replicaStoreSpy{InstanceStore: svc.store}
	svc.store = spy
	replica := createReplica(t, svc)
	if replica.Status != string(domain.StatusActive) {
		t.Fatalf("status %s", replica.Status)
	}
	if got := spy.pinnedWrites(); len(got) != 1 || got[0] != string(domain.StatusProvisioning) {
		t.Fatalf("the activate write was not pinned to PROVISIONING: %v", got)
	}
}
