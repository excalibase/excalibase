package service

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

const (
	rotReaderCurrent = "projects/rot-db/credentials/" + roleReader
	rotReplicaReader = "projects/rot-rep/credentials/" + roleReader
)

func seedReader(h *rotationHarness) {
	h.vault.data[rotReaderCurrent] = map[string]string{
		"host": "h.local", "port": "5432", "database": "app", "username": roleReader, "password": testutil.FixturePassword(roleReader),
	}
}

// addReplicaOf adds a live replica of the rotated project with its own filed copy of the read-only login, as
// the builder files it.
func addReplicaOf(t *testing.T, h *rotationHarness, id, status string) string {
	t.Helper()
	replica := &domain.DatabaseInstance{ProjectID: id, OrgID: "org1", Namespace: "org1-" + id, DBType: domain.PostgreSQL,
		Tier: domain.Free, Status: status, Kind: domain.KindReadReplica, SourceProjectID: rotProject, Infra: domain.NewInfraNames(id)}
	if err := h.store.Create(replica); err != nil {
		t.Fatal(err)
	}
	// The real store lists replicas; the harness's failing wrapper does not.
	h.svc.store = h.store
	path := "projects/" + id + "/credentials/" + roleReader
	h.vault.data[path] = map[string]string{"host": id + ".svc", "port": "5432", "database": "app", "username": roleReader, "password": "stale-" + id}
	return path
}

// EXC-956 round 3: the read-only login rotates like any other, its sessions end, and the copy each replica
// files of it is replaced, since nothing on the replica side holds the password but that record.
func TestRotation_WithReplicasTheReadOnlyLoginRotatesItsSessionsEndAndEachReplicaIsRefiled(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	h.clusterWithReplicas()
	h.readRoleOn()
	first := addReplicaOf(t, h, "rot-rep", "ACTIVE")
	second := addReplicaOf(t, h, "rot-rep2", "ACTIVE")
	readerBefore := h.vault.data[rotReaderCurrent]["password"]
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil {
		t.Fatal(err)
	}
	now := h.vault.data[rotReaderCurrent]["password"]
	if now == readerBefore {
		t.Fatal("the read-only login was not rotated")
	}
	for _, path := range []string{first, second} {
		if h.vault.data[path]["password"] != now || h.vault.data[path]["host"] == "" {
			t.Errorf("%s holds %v", path, h.vault.data[path])
		}
	}
	if len(got.StaleReplicas) != 0 {
		t.Errorf("stale %v", got.StaleReplicas)
	}
	ended := strings.Join(sessionScripts(h.kube), "\n")
	if !strings.Contains(ended, hex.EncodeToString([]byte(roleReader))) {
		t.Errorf("the reader's sessions were not ended: %q", ended)
	}
}

func TestRotation_WithoutReplicasTheReadOnlyLoginRotatesToo(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	readerBefore := h.vault.data[rotReaderCurrent]["password"]
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatal(err)
	}
	if h.vault.data[rotReaderCurrent]["password"] == readerBefore {
		t.Error("the read-only login was never rotated")
	}
}

// A replica being deleted, or one that never came up, holds no live copy and never blocks a rotation.
func TestRotation_AFailedOrDeletingReplicaDoesNotBlockTheReader(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	addReplicaOf(t, h, "rot-rep", "FAILED")
	delete(h.vault.data, rotReplicaReader)
	addReplicaOf(t, h, "rot-rep2", string(domain.StatusPendingDeletion))
	if got, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil || len(got.StaleReplicas) != 0 {
		t.Fatalf("%v %+v", err, got)
	}
}

// A copy that cannot be re-filed is told to the caller, never a plain success, and the next rotation re-files it.
type replicaRefusingVault struct {
	*fakeVault
	refuse string
}

func (v *replicaRefusingVault) Put(p string, d map[string]string) error {
	if p == v.refuse {
		return errors.New("vault unavailable")
	}
	return v.fakeVault.Put(p, d)
}

func TestRotation_AReplicaCopyThatCannotBeRefiledIsNamedAndRetriedNextTime(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	path := addReplicaOf(t, h, "rot-rep", "ACTIVE")
	h.svc.SetVault(&replicaRefusingVault{fakeVault: h.vault, refuse: path})
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil {
		t.Fatalf("the rotation itself happened and its answer must not be lost: %v", err)
	}
	if len(got.StaleReplicas) != 1 || got.StaleReplicas[0] != "rot-rep" {
		t.Fatalf("stale %v", got.StaleReplicas)
	}
	h.svc.SetVault(h.vault)
	got, err = h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 0 || h.vault.data[path]["password"] != h.vault.data[rotReaderCurrent]["password"] {
		t.Fatalf("the next rotation did not re-file: %v %+v", err, got)
	}
}

func TestRotation_ALiveReplicaWithNoFiledCopyIsReportedStale(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	path := addReplicaOf(t, h, "rot-rep", "ACTIVE")
	delete(h.vault.data, path)
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 1 {
		t.Fatalf("%v %+v", err, got)
	}
}

// The builder files the read-only login when the copy is done, so a rotation that landed during the copy is not lost.
func TestKubernetesReplicaBuild_FilesTheReadOnlyPasswordTheSourceHoldsWhenTheCopyEnds(t *testing.T) {
	svc, kube, vault := builtReplicaSetup(t)
	_ = kube
	replica := createReplica(t, svc)
	vault.data[vaultCredentialPath(replicaSrcID, roleReader)]["password"] = "rotated-during-copy"
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	builder := svc.replicaBuilder.(*kubeReplicaBuilder)
	if err := builder.activate(context.Background(), replica, source); err != nil {
		t.Fatal(err)
	}
	if got := vault.data[vaultCredentialPath(replica.ProjectID, roleReader)]["password"]; got != "rotated-during-copy" {
		t.Errorf("the replica was filed %q", got)
	}
}

// A rotation that did not change the read-only login has nothing to re-file, so it reports nothing stale.
func TestRotation_ThatLeavesTheReadOnlyLoginAloneRefilesNothing(t *testing.T) {
	h := newRotationHarness(t)
	path := addReplicaOf(t, h, "rot-rep", "ACTIVE")
	delete(h.vault.data, path)
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 0 {
		t.Fatalf("%v %+v", err, got)
	}
}
