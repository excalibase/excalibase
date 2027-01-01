package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

const replicaSrcID = "proj-src0001"

// builtReplicaSetup is a service with the Kubernetes replica builder over a running source that has a
// read-only login filed.
func builtReplicaSetup(t *testing.T, changes ...func(*domain.DatabaseInstance)) (*ProvisioningService, *k8s.MockClient, *fakeVault) {
	t.Helper()
	changes = append([]func(*domain.DatabaseInstance){func(src *domain.DatabaseInstance) {
		src.DatabaseName, src.Username, src.Host = "shop", "owner1", "src-rw.org1-proj-src0001.svc.cluster.local"
		src.PostgresVersion = "17"
	}}, changes...)
	svc, _ := replicaSetup(t, nil, changes...)
	kube := svc.k8sClient.(*k8s.MockClient)
	kube.AutoReconcileClusters = true
	vault := svc.vault.(*fakeVault)
	vault.data[vaultCredentialPath(replicaSrcID, roleReader)] = map[string]string{
		"host": "src-rw.org1-proj-src0001.svc.cluster.local", "port": "5432", "database": "shop", "username": roleReader, "password": "reader-pw"}
	svc.UseKubernetesReplicaBuilder()
	return svc, kube, vault
}

func createReplica(t *testing.T, svc *ProvisioningService) *domain.DatabaseInstance {
	t.Helper()
	replica, err := svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "reports", OwnerID: "u-admin"})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := svc.store.FindByProjectID(replica.ProjectID)
	if err != nil || stored == nil {
		t.Fatalf("stored replica: %v %v", stored, err)
	}
	return stored
}

func TestKubernetesReplicaBuild_StreamsFromTheSourceWithItsOwnReplicationLoginAndPolicy(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	if replica.Status != string(domain.StatusActive) {
		t.Fatalf("status %s (%s)", replica.Status, replica.FailureReason)
	}
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	access, ok := kube.ReplicaAccess[source.Namespace+"/"+replica.ProjectID]
	if !ok {
		t.Fatalf("the source was not set up for the replica: %v", kube.ReplicaAccess)
	}
	if access.SourceCluster != source.Infra.PostgresCluster() || access.ReplicaNamespace != replica.Namespace || !strings.HasPrefix(access.Role, "replica_") || len(access.Password) < 24 {
		t.Errorf("access %+v", access)
	}
	cluster := kube.CRDs[replica.Namespace+"/"+replica.Infra.PostgresCluster()]
	if cluster == nil {
		t.Fatal("no replica cluster was applied")
	}
	if on, _, _ := unstructured.NestedBool(cluster.Object, "spec", "replica", "enabled"); !on {
		t.Error("the cluster is not a replica")
	}
	if kube.Namespaces[replica.Namespace] != true {
		t.Error("the replica has no fenced namespace of its own")
	}
}

func TestKubernetesReplicaBuild_CopiesOnlyTheCertificateOfTheSourcesCA(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	// Look the copy up by its exact name: a random project id can itself contain "ca".
	copied := kube.Secrets[replica.Namespace+"/"+replica.Infra.PostgresCluster()+"-source-ca"]
	if copied == nil || len(copied["ca.crt"]) == 0 {
		t.Fatalf("no CA reached the replica namespace: %v", kube.Secrets)
	}
	if _, key := copied["ca.key"]; key || len(copied) != 1 {
		t.Errorf("the copy holds more than the certificate: %v", len(copied))
	}
	// EXC-1600: the source's own certificate ends within three months, and the copy has to outlast it.
	if left := time.Until(copyEnds(t, copied["ca.crt"])); left < 9*365*24*time.Hour {
		t.Errorf("the copy ends in %s, want more than nine years", left)
	}
}

func TestKubernetesReplicaBuild_FilesOnlyTheReadOnlyLoginForTheReplica(t *testing.T) {
	svc, _, vault := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	reader := vault.data[vaultCredentialPath(replica.ProjectID, roleReader)]
	if reader["username"] != roleReader || reader["password"] != "reader-pw" || reader["database"] != "shop" {
		t.Fatalf("reader record %v", reader)
	}
	if !strings.Contains(reader["host"], replica.Infra.PostgresCluster()) || strings.Contains(reader["host"], "src-rw") {
		t.Errorf("the record points at %q, not at the replica", reader["host"])
	}
	for path := range vault.data {
		if strings.HasPrefix(path, vaultCredentialPrefix(replica.ProjectID)) && path != vaultCredentialPath(replica.ProjectID, roleReader) {
			t.Errorf("a replica holds a credential that can write: %s", path)
		}
	}
	if replica.Username != roleReader || replica.ReadOnlyHost != "" {
		t.Errorf("the row names %q and read host %q", replica.Username, replica.ReadOnlyHost)
	}
}

func TestKubernetesReplicaBuild_ASourceWithoutAReadOnlyLoginIsRefusedBeforeAnyRow(t *testing.T) {
	svc, _, vault := builtReplicaSetup(t)
	delete(vault.data, vaultCredentialPath(replicaSrcID, roleReader))
	_, err := svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "r"})
	if err == nil || !strings.Contains(err.Error(), "read-only login") {
		t.Fatalf("err %v", err)
	}
	if replicas, _ := svc.replicasOf(replicaSrcID); len(replicas) != 0 {
		t.Errorf("a row was left: %v", replicas)
	}
}

func TestKubernetesReplicaBuild_AFailureAfterTheSourceWasChangedUndoesIt(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	kube.CRDError = errors.New("cluster refused")
	replica := createReplica(t, svc)
	if replica.Status != "FAILED" || !strings.Contains(replica.FailureReason, "cluster refused") {
		t.Fatalf("status %s, reason %q", replica.Status, replica.FailureReason)
	}
	if len(kube.ReplicaAccess) != 0 {
		t.Errorf("the source keeps a login for a replica that never existed: %v", kube.ReplicaAccess)
	}
	if kube.Namespaces[replica.Namespace] {
		t.Error("the half-built namespace stayed")
	}
}

func TestKubernetesReplicaBuild_ASuspendedOrgBuildsNothing(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	svc.SetOrgGuard(suspendedGuardOver(t, source, "org1"))
	_, err := svc.CreateReadReplica(context.Background(), replicaSrcID, ReplicaRequest{Name: "r"})
	if err == nil {
		t.Fatal("a replica was admitted for a suspended org")
	}
	if len(kube.ReplicaAccess) != 0 {
		t.Errorf("the source was changed: %v", kube.ReplicaAccess)
	}
}

func TestKubernetesReplicaBuild_DeletingAReplicaRemovesItsAccessFromTheSource(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	if len(kube.ReplicaAccess) != 1 {
		t.Fatalf("setup: %v", kube.ReplicaAccess)
	}
	if err := svc.DeprovisionWithOptions(context.Background(), replica.ProjectID, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(kube.ReplicaAccess) != 0 {
		t.Errorf("the source still admits the deleted replica: %v", kube.ReplicaAccess)
	}
	if _, err := svc.store.FindByProjectID(replicaSrcID); err != nil {
		t.Errorf("the source went with it: %v", err)
	}
}

func TestKubernetesReplicaBuild_ARepeatedBuildIsSafe(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	if err := svc.replicaBuilder.BuildReplica(context.Background(), replica, source); err != nil {
		t.Fatalf("the second build: %v", err)
	}
	if len(kube.ReplicaAccess) != 1 {
		t.Errorf("access %v", kube.ReplicaAccess)
	}
}

// A cluster that exists cannot be replaced without the version it was read at, so a repeated build reads it,
// changes it and replaces it under that version, as a real API server needs.
func TestKubernetesReplicaBuild_ARepeatedBuildReplacesTheLiveClusterUnderItsVersion(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	kube.StrictClusterUpdates = true
	replica := createReplica(t, svc)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	key := replica.Namespace + "/" + replica.Infra.PostgresCluster()
	built, _, _ := unstructured.NestedString(kube.CRDs[key].Object, "spec", "imageName")
	drifted, _ := kube.GetCRD(context.Background(), k8s.CNPGClusterGVR, replica.Namespace, replica.Infra.PostgresCluster())
	_ = unstructured.SetNestedField(drifted.Object, "drifted/image:0", "spec", "imageName")
	if err := kube.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, replica.Namespace, drifted); err != nil {
		t.Fatal(err)
	}
	kube.Calls = nil
	if err := svc.replicaBuilder.BuildReplica(context.Background(), replica, source); err != nil {
		t.Fatalf("the second build: %v", err)
	}
	if now, _, _ := unstructured.NestedString(kube.CRDs[key].Object, "spec", "imageName"); now != built || built == "" {
		t.Errorf("the repeated build left the image at %q, want %q", now, built)
	}
	read, replaced := 0, 0
	for _, call := range kube.Calls {
		switch call {
		case "GetCRD:" + key:
			read++
		case "UpdateCRD:" + key:
			replaced++
		}
	}
	if read == 0 || replaced != 1 {
		t.Errorf("the cluster was read %d times and replaced %d times: %v", read, replaced, kube.Calls)
	}
	if on, _, _ := unstructured.NestedBool(kube.CRDs[key].Object, "spec", "replica", "enabled"); !on {
		t.Error("the repeated build left the cluster off replica mode")
	}
}

func TestKubernetesReplicaBuild_ARepeatedBuildRacedByAnotherWriterReadsAgain(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	kube.StrictClusterUpdates = true
	replica := createReplica(t, svc)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	kube.UpdateCRDConflicts = 2
	if err := svc.replicaBuilder.BuildReplica(context.Background(), replica, source); err != nil {
		t.Fatalf("a conflict ended the build: %v", err)
	}
}

// A replica that has been promoted is not a replica again because a build ran late.
func TestKubernetesReplicaBuild_ARepeatedBuildLeavesAPromotedClusterAlone(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	kube.StrictClusterUpdates = true
	replica := createReplica(t, svc)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	key := replica.Namespace + "/" + replica.Infra.PostgresCluster()
	live, _ := kube.GetCRD(context.Background(), k8s.CNPGClusterGVR, replica.Namespace, replica.Infra.PostgresCluster())
	_ = unstructured.SetNestedField(live.Object, false, "spec", "replica", "enabled")
	if err := kube.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, replica.Namespace, live); err != nil {
		t.Fatal(err)
	}
	if err := svc.replicaBuilder.BuildReplica(context.Background(), replica, source); err != nil {
		t.Fatalf("the late build: %v", err)
	}
	if on, _, _ := unstructured.NestedBool(kube.CRDs[key].Object, "spec", "replica", "enabled"); on {
		t.Error("a late build made a promoted database a replica again")
	}
}

func TestAReplicaRefusesTheOperationsThatWriteOrReshapeItWhileItStreams(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	for op := range refusedOnReplica {
		_, release, err := svc.holdProject(context.Background(), replica.ProjectID, op, requireActive)
		if err == nil {
			release()
			t.Errorf("%s was allowed on a replica", op)
			continue
		}
		if !errors.Is(err, ErrReplicaReadOnly) {
			t.Errorf("%s: %v", op, err)
		}
	}
	for _, op := range []ProjectOperation{OperationResize, OperationPause, OperationDeletion} {
		_, release, err := svc.holdProject(context.Background(), replica.ProjectID, op, requireActive)
		if err != nil {
			t.Errorf("%s was refused: %v", op, err)
			continue
		}
		release()
	}
}

func TestAPrimaryIsNotRefusedThoseOperations(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	for op := range refusedOnReplica {
		_, release, err := svc.holdProject(context.Background(), replicaSrcID, op, requireActive)
		if errors.Is(err, ErrReplicaReadOnly) {
			t.Errorf("%s: a primary was refused as a replica", op)
		}
		if release != nil {
			release()
		}
	}
}

func TestKubernetesReplicaBuild_TheReplicaIsCountedAgainstThePlanBudgetAsOneCopyOfTheSourcesSize(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t, func(src *domain.DatabaseInstance) { src.StorageSize = "20Gi" })
	reserver := &recordingReserver{}
	svc.SetBudgetReserver(reserver)
	replica := createReplica(t, svc)
	if replica.Status != string(domain.StatusActive) || len(reserver.asked) != 1 {
		t.Fatalf("status %s, reservations %+v", replica.Status, reserver.asked)
	}
	got := reserver.asked[0]
	if got.Copies != 1 || got.PerCopy.DiskBytes != 20<<30 || got.PerCopy.CPUMilli == 0 || got.PerCopy.MemoryBytes == 0 {
		t.Errorf("reservation %+v", got)
	}
}

func TestKubernetesReplicaBuild_ARefusedBudgetBuildsNothingAndSaysWhy(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t, func(src *domain.DatabaseInstance) { src.StorageSize = "20Gi" })
	svc.SetBudgetReserver(&recordingReserver{err: &planbudget.Refusal{Dimension: "memory"}})
	replica := createReplica(t, svc)
	if replica.Status != "FAILED" || !strings.Contains(replica.FailureReason, "budget") {
		t.Fatalf("status %s, reason %q", replica.Status, replica.FailureReason)
	}
	if len(kube.ReplicaAccess) != 0 || kube.Namespaces[replica.Namespace] {
		t.Error("something was made for a replica the plan does not hold")
	}
}

func TestKubernetesReplicaBuild_AFailedBuildGivesTheReservedSizeBack(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t, func(src *domain.DatabaseInstance) { src.StorageSize = "20Gi" })
	reserver := &recordingReserver{}
	svc.SetBudgetReserver(reserver)
	kube.CRDError = errors.New("cluster refused")
	createReplica(t, svc)
	if len(reserver.restored) != 1 || reserver.held.Copies != 0 {
		t.Errorf("restored %+v, held %+v", reserver.restored, reserver.held)
	}
}

func TestKubernetesReplicaBuild_ASourceSuspendedWhileTheBuildWaitedIsNotStreamedFrom(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	if err := svc.k8sClient.RemoveReplicaStreamingAccess(context.Background(), k8s.ReplicaStreamingSpec{SourceNamespace: source.Namespace, ReplicaID: replica.ProjectID}); err != nil {
		t.Fatal(err)
	}
	svc.SetOrgGuard(suspendedGuardOver(t, source, "org1"))
	err := svc.replicaBuilder.BuildReplica(context.Background(), replica, source)
	if !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("err %v: a suspended org's source was streamed from", err)
	}
	if len(kube.ReplicaAccess) != 0 {
		t.Errorf("the source was changed: %v", kube.ReplicaAccess)
	}
}

func TestDeletingAPrimaryDoesNotTouchAnyReplicaAccess(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	kube.Calls = nil
	if err := svc.DeprovisionWithOptions(context.Background(), replicaSrcID, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, call := range kube.Calls {
		if strings.HasPrefix(call, "RemoveReplicaStreamingAccess") {
			t.Errorf("a primary's teardown called %s", call)
		}
	}
}
