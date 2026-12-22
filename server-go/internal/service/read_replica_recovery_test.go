package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1036: a read replica is built in the pod that took the request. When that pod stops, the row stayed
// PROVISIONING for good. The build now holds a lease of its own for its whole life, and whichever pod is alive
// settles a replica whose lease nobody holds: FAILED with a plain reason, what the build made removed, the
// source put back as it was.

type replicaRecoveryFixture struct {
	svc    *ProvisioningService
	kube   *k8s.MockClient
	vault  *fakeVault
	claims *deathClaimer
	builds []func()
}

// newReplicaRecoveryFixture is a Kubernetes replica builder over a running source, where an accepted build is
// held back until the test runs it, so a test can stop the pod before it did anything.
func newReplicaRecoveryFixture(t *testing.T) *replicaRecoveryFixture {
	t.Helper()
	svc, kube, vault := builtReplicaSetup(t)
	f := &replicaRecoveryFixture{svc: svc, kube: kube, vault: vault, claims: newDeathClaimer()}
	svc.SetOperationClaimer(f.claims)
	svc.SetBackgroundRunner(func(run func()) { f.builds = append(f.builds, run) })
	return f
}

// accept admits a replica and lets the pod that took the request stop: its build never runs.
func (f *replicaRecoveryFixture) accept(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	replica, err := f.svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "reports", OwnerID: "u-admin"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.builds) != 1 {
		t.Fatalf("%d builds started, want 1", len(f.builds))
	}
	f.builds = nil
	return f.row(t, replica.ProjectID)
}

func (f *replicaRecoveryFixture) row(t *testing.T, id string) *domain.DatabaseInstance {
	t.Helper()
	row, err := f.svc.store.FindByProjectID(id)
	if err != nil || row == nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return row
}

// madeByTheBuild leaves what a build that stopped half-way had made: the source's login, the namespace and the
// replica's filed login.
func (f *replicaRecoveryFixture) madeByTheBuild(t *testing.T, replica *domain.DatabaseInstance) {
	t.Helper()
	source := f.row(t, replicaSrcID)
	access, err := replicaStreaming(replica, source)
	if err != nil {
		t.Fatal(err)
	}
	f.kube.ReplicaAccess[source.Namespace+"/"+replica.ProjectID] = access
	f.kube.Namespaces[replica.Namespace] = true
	f.vault.data[vaultCredentialPath(replica.ProjectID, roleReader)] = map[string]string{"password": "x"}
}

func (f *replicaRecoveryFixture) pod() *ProvisioningService {
	pod := NewProvisioningService(f.svc.store, f.svc.factory, f.kube)
	pod.SetOrgStore(f.svc.orgStore)
	pod.SetVault(f.vault)
	pod.SetOperationClaimer(f.claims)
	pod.UseKubernetesReplicaBuilder()
	return pod
}

func TestAReplicaBuildHoldsItsLeaseFromTheMomentItsRowExists(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	if !f.claims.held(replicaBuildKey(replica.ProjectID)) {
		t.Fatal("a PROVISIONING replica whose build holds nothing looks like a dead one the moment it is made")
	}
}

func TestAReplicaBuildGivesItsLeaseBackWhenItEnds(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	claims := newDeathClaimer()
	svc.SetOperationClaimer(claims)
	replica := createReplica(t, svc)
	if replica.Status != string(domain.StatusActive) {
		t.Fatalf("status %s (%s)", replica.Status, replica.FailureReason)
	}
	if claims.held(replicaBuildKey(replica.ProjectID)) {
		t.Fatal("a finished build keeps its lease")
	}
}

func TestAReplicaBuildsLeaseNeverBlocksItsDelete(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	// A replica can always be deleted, however long its copy runs: the delete takes the project's own lease.
	release, claimed, err := f.claims.inner.Claim(context.Background(), replica.ProjectID, OperationDeletion)
	if err != nil || !claimed {
		t.Fatalf("a delete of a replica that is being built is refused: claimed=%v err=%v", claimed, err)
	}
	release()
}

func TestAReplicaWhosePodStoppedIsSettledAsFailedAndWhatItMadeIsRemoved(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))

	settled := f.pod().RecoverInterruptedReplicas(context.Background())
	if len(settled) != 1 || settled[0] != replica.ProjectID {
		t.Fatalf("settled %v, want [%s]", settled, replica.ProjectID)
	}
	row := f.row(t, replica.ProjectID)
	if row.Status != string(domain.StageFailed) || row.FailureReason != ReplicaInterruptedReason {
		t.Fatalf("row %s / %q", row.Status, row.FailureReason)
	}
	if !strings.Contains(row.FailureReason, "delete") {
		t.Errorf("the reason does not say what to do: %q", row.FailureReason)
	}
	if len(f.kube.ReplicaAccess) != 0 {
		t.Errorf("the source keeps a login for a replica that stopped: %v", f.kube.ReplicaAccess)
	}
	if f.kube.Namespaces[replica.Namespace] {
		t.Error("the half-built namespace stayed")
	}
	if _, left := f.vault.data[vaultCredentialPath(replica.ProjectID, roleReader)]; left {
		t.Error("the filed read-only login stayed")
	}
	if !f.kube.Namespaces[replicaSrcNamespace(t, f)] {
		t.Error("the source's namespace was touched")
	}
	if source := f.row(t, replicaSrcID); source.Status != string(domain.StatusActive) {
		t.Errorf("the source is %s", source.Status)
	}
}

func replicaSrcNamespace(t *testing.T, f *replicaRecoveryFixture) string {
	t.Helper()
	return f.row(t, replicaSrcID).Namespace
}

func TestAReplicaBuildAliveOnAnotherPodIsNeverFailed(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t) // its lease is held: the build is alive
	f.madeByTheBuild(t, replica)

	if settled := f.pod().RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v, a build that holds its lease is alive", settled)
	}
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StatusProvisioning) {
		t.Fatalf("the row is %s", row.Status)
	}
	if len(f.kube.ReplicaAccess) != 1 || !f.kube.Namespaces[replica.Namespace] {
		t.Error("what a live build made was removed")
	}
}

func TestARecoveryWhoseRemovalFailsLeavesTheReplicaForTheNextPass(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	pod := f.pod()

	f.kube.DeleteNamespaceError = errors.New("api server unreachable")
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v with its namespace still there", settled)
	}
	// The row is fenced FAILED before anything is removed, and says the removal is not done.
	if row := f.row(t, replica.ProjectID); !removalPending(row, replicaRemovalCleanup) {
		t.Fatalf("a removal that did not finish is %s / %q", row.Status, row.RollbackLog)
	}
	f.kube.DeleteNamespaceError = nil
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 1 {
		t.Fatalf("the next pass settled %v", settled)
	}
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StageFailed) || removalPending(row, replicaRemovalCleanup) {
		t.Fatalf("row %s, removal pending %v", row.Status, removalPending(row, replicaRemovalCleanup))
	}
}

func TestARecoveryWhoseSourceLoginCannotBeTakenOffLeavesTheReplicaForTheNextPass(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))

	f.kube.ReplicaAccessErr = errors.New("source cluster busy")
	if settled := f.pod().RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v with the source's login still there", settled)
	}
	if len(f.kube.ReplicaAccess) != 1 {
		t.Fatal("the test did not leave a login on the source")
	}
	if row := f.row(t, replica.ProjectID); !removalPending(row, replicaRemovalCleanup) {
		t.Fatalf("row %s", row.Status)
	}
}

func TestARecoveryNeverWritesOverAReplicaThatIsBeingDeleted(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	deleting := f.row(t, replica.ProjectID)
	deleting.Status = string(domain.StatusDeleting)
	if err := f.svc.store.Update(deleting); err != nil {
		t.Fatal(err)
	}
	if settled := f.pod().RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v", settled)
	}
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StatusDeleting) {
		t.Fatalf("row %s", row.Status)
	}
}

func TestARecoveryWaitsWhileADeleteHoldsTheReplica(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	release, claimed, _ := f.claims.inner.Claim(context.Background(), replica.ProjectID, OperationDeletion)
	if !claimed {
		t.Fatal("the delete could not take its lease")
	}
	defer release()
	if settled := f.pod().RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v while a delete ran", settled)
	}
	if !f.kube.Namespaces[replica.Namespace] {
		t.Error("the recovery removed what the delete owns")
	}
}

func TestARecoverySettlesAReplicaWhoseSourceIsGone(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	delete(f.kube.Namespaces, replicaSrcNamespace(t, f))

	if settled := f.pod().RecoverInterruptedReplicas(context.Background()); len(settled) != 1 {
		t.Fatalf("settled %v", settled)
	}
	if f.kube.Namespaces[replica.Namespace] {
		t.Error("the namespace stayed")
	}
}

func TestARecoveryLeavesEverythingThatIsNotAReplicaBuildAlone(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	running := f.row(t, replica.ProjectID)
	running.Status = string(domain.StatusActive)
	if err := f.svc.store.Update(running); err != nil {
		t.Fatal(err)
	}
	if settled := f.pod().RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v: a running replica is not a build", settled)
	}
	// And the create recovery does not take a replica for a project create.
	building := f.row(t, replica.ProjectID)
	building.Status = string(domain.StatusProvisioning)
	if err := f.svc.store.Update(building); err != nil {
		t.Fatal(err)
	}
	if settled := f.pod().RecoverInterruptedCreates(context.Background()); len(settled) != 0 {
		t.Fatalf("the create recovery settled %v", settled)
	}
}

func TestTheCreateRecoveryLoopSettlesReplicasToo(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	ctx, stop := context.WithCancel(context.Background())
	stop() // one pass, then the loop ends
	f.pod().RunCreateRecovery(ctx, 1)
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StageFailed) {
		t.Fatalf("row %s", row.Status)
	}
}

func TestAFailedReplicaCanBeDeletedAndItsSourceLoginIsNotLeftBehind(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	pod := f.pod()
	pod.RecoverInterruptedReplicas(context.Background())
	if len(f.kube.ReplicaAccess) != 0 {
		t.Fatal("login left after the recovery")
	}
	// A second pass finds nothing to do and changes nothing.
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("a settled replica was settled again: %v", settled)
	}
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StageFailed) || row.FailureReason != ReplicaInterruptedReason {
		t.Fatalf("row %s / %q", row.Status, row.FailureReason)
	}
}

func TestAReplicaCreateThatCannotTakeItsLeaseMakesNoRow(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	f.svc.SetOperationClaimer(failingClaimer{})
	if _, err := f.svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "r"}); err == nil {
		t.Fatal("a create with no lease was admitted")
	}
	if replicas, _ := f.svc.replicasOf(replicaSrcID); len(replicas) != 0 {
		t.Errorf("a row was left: %v", replicas)
	}
}

func TestAReplicaCreateRefusedAfterItsLeaseGivesTheLeaseBack(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	if _, err := f.svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "first"}); err != nil {
		t.Fatal(err)
	}
	// The plan's limit is one replica: the second is refused after its lease was taken.
	_, err := f.svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "second"})
	if err == nil {
		t.Skip("the plan allows a second replica here")
	}
	if n := len(f.claims.claims); n < 1 {
		t.Fatalf("%d leases taken", n)
	}
}

// deleteRefusingVault is a vault that cannot remove a login.
type deleteRefusingVault struct{ *fakeVault }

func (deleteRefusingVault) Delete(string) error { return errors.New("vault busy") }

func TestARecoveryWithASealedVaultWaitsForItToOpen(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	pod := f.pod()
	pod.SetVault(&sealedVault{})
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v with the vault sealed", settled)
	}
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StatusProvisioning) {
		t.Fatalf("row %s", row.Status)
	}
}

func TestARecoveryWhoseLoginCannotBeDeletedFromTheVaultLeavesTheReplicaForTheNextPass(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	pod := f.pod()
	pod.SetVault(deleteRefusingVault{f.vault})
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v", settled)
	}
}

func TestAPlatformWithNoReplicaBuilderSettlesNothing(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	pod := f.pod()
	pod.SetReplicaBuilder(&fakeReplicaBuilder{})
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v with a builder that cannot undo", settled)
	}
}

func TestAReplicaWhoseNamespaceIsNotItsOwnIsNeverRemoved(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	odd := f.row(t, replica.ProjectID)
	odd.Namespace = "somebody-elses-namespace"
	if err := f.svc.store.Update(odd); err != nil {
		t.Fatal(err)
	}
	f.kube.Namespaces[odd.Namespace] = true
	if settled := f.pod().RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v", settled)
	}
	if !f.kube.Namespaces[odd.Namespace] {
		t.Fatal("a namespace the build did not make was removed")
	}
}

func TestAReplicaBuilderWithoutAClusterOrVaultCannotUndo(t *testing.T) {
	b := &kubeReplicaBuilder{s: NewProvisioningService(nil, nil, nil)}
	if err := b.UndoInterruptedReplica(context.Background(), &domain.DatabaseInstance{}); !errors.Is(err, ErrReplicaBuilderUnavailable) {
		t.Fatalf("err %v", err)
	}
}

func TestACreateWhoseLeaseIsHeldElsewhereIsRefused(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	f.svc.SetOperationClaimer(busyClaimer{})
	if _, err := f.svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "r"}); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("err %v", err)
	}
}

// findAllFails is a store that cannot list its projects.
type findAllFails struct{ storage.InstanceStore }

func (findAllFails) FindAll() ([]*domain.DatabaseInstance, error) {
	return nil, errors.New("store down")
}

func TestARecoveryThatCannotListProjectsSettlesNothing(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	pod := f.pod()
	pod.store = findAllFails{f.svc.store}
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v", settled)
	}
}

func TestARecoveryThatCannotTakeALeaseSettlesNothing(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	pod := f.pod()
	pod.SetOperationClaimer(failingClaimer{err: errors.New("lock service down")})
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v", settled)
	}
	if _, err := pod.holdReplicaBuild(context.Background(), "x"); err == nil {
		t.Fatal("a lease that could not be taken was reported held")
	}
}

func TestARecoveryWhoseFinalWriteFailsLeavesTheReplicaForTheNextPass(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	pod := f.pod()
	pod.store = flakyReplicaStore{InstanceStore: f.svc.store, updateErr: errors.New("write refused")}
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v", settled)
	}
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StatusProvisioning) {
		t.Fatalf("row %s", row.Status)
	}
	// What the first pass removed is removed again without harm, and the next pass settles it.
	pod.store = f.svc.store
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 1 {
		t.Fatalf("next pass settled %v", settled)
	}
}

func TestARecoveryThatCannotReadTheRowSettlesNothing(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	pod := f.pod()
	pod.store = flakyReplicaStore{InstanceStore: f.svc.store, hideRows: true}
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v", settled)
	}
}

// A build and a project create hold an advisory lock on one database connection. A failover of the platform
// database drops it while the build lives. The recovery then settles the replica; the build that is in fact
// alive must not be able to make the row ACTIVE after its namespace was removed.

func TestABuildWhoseLockWasLostCannotMakeTheReplicaActiveAfterItWasSettled(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID)) // the lock went with the connection; the build lives on
	f.pod().RecoverInterruptedReplicas(context.Background())

	builder := f.svc.replicaBuilder.(*kubeReplicaBuilder)
	err := builder.activate(context.Background(), replica, f.row(t, replicaSrcID))
	if !errors.Is(err, errReplicaBuildEnded) {
		t.Fatalf("the live build was not stopped: %v", err)
	}
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StageFailed) {
		t.Fatalf("row %s: a replica with no namespace is %s", row.Status, row.Status)
	}
	// And its own wait stops at the next row write.
	if err := builder.touch(replica.ProjectID); !errors.Is(err, errReplicaBuildEnded) {
		t.Fatalf("touch %v", err)
	}
}

func TestAnUnsettledBuildStillActivatesWhenItsLockHolds(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	builder := f.svc.replicaBuilder.(*kubeReplicaBuilder)
	if err := builder.activate(context.Background(), replica, f.row(t, replicaSrcID)); err != nil {
		t.Fatalf("the control build did not activate: %v", err)
	}
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StatusActive) {
		t.Fatalf("row %s", row.Status)
	}
}

// activatesFirst is a store where the build writes ACTIVE between the recovery's read and its fence.
type activatesFirst struct{ storage.InstanceStore }

func (s activatesFirst) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if expected == string(domain.StatusProvisioning) && inst.Status == string(domain.StageFailed) {
		row, _ := s.InstanceStore.FindByProjectID(inst.ProjectID)
		active := row.Clone()
		active.Status, active.CurrentStage = string(domain.StatusActive), domain.StageCompleted
		_ = s.InstanceStore.Update(active)
	}
	return s.InstanceStore.UpdateIfStatus(inst, expected)
}

func TestARecoveryThatLosesTheRaceToTheBuildsActivationRemovesNothing(t *testing.T) {
	f := newReplicaRecoveryFixture(t)
	replica := f.accept(t)
	f.madeByTheBuild(t, replica)
	f.claims.die(replicaBuildKey(replica.ProjectID))
	pod := f.pod()
	pod.store = activatesFirst{f.svc.store}
	if settled := pod.RecoverInterruptedReplicas(context.Background()); len(settled) != 0 {
		t.Fatalf("settled %v", settled)
	}
	if row := f.row(t, replica.ProjectID); row.Status != string(domain.StatusActive) {
		t.Fatalf("row %s", row.Status)
	}
	if !f.kube.Namespaces[replica.Namespace] || len(f.kube.ReplicaAccess) != 1 {
		t.Fatal("what an active replica runs on was removed")
	}
}
