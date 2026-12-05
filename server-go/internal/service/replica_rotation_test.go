package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

const rotReaderCurrent = "projects/rot-db/credentials/" + roleReader

func seedReader(h *rotationHarness) {
	h.vault.data[rotReaderCurrent] = map[string]string{
		"host": "h.local", "port": "5432", "database": "app", "username": roleReader, "password": testutil.FixturePassword(roleReader),
	}
}

func addReplicaOf(t *testing.T, h *rotationHarness) {
	t.Helper()
	replica := &domain.DatabaseInstance{ProjectID: "rot-rep", OrgID: "org1", Namespace: "org1-rot-rep", DBType: domain.PostgreSQL,
		Tier: domain.Free, Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: rotProject, Infra: domain.NewInfraNames("rot-rep")}
	if err := h.store.Create(replica); err != nil {
		t.Fatal(err)
	}
	// The real store lists replicas; the harness's failing wrapper does not.
	h.svc.store = h.store
}

// EXC-956 round 2: a leaked owner or app password must stay rotatable while replicas exist; only the read-only
// login, whose password every replica holds, is kept.
func TestRotation_WithReplicasTheOwnerAndAppRotateAndTheReadOnlyLoginIsKept(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	addReplicaOf(t, h)
	ownerBefore, appBefore := h.vault.data[rotAdminCurrent]["password"], h.vault.data[rotAppCurrent]["password"]
	readerBefore := h.vault.data[rotReaderCurrent]["password"]
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("a rotation was refused: %v", err)
	}
	if h.vault.data[rotAdminCurrent]["password"] == ownerBefore || h.vault.data[rotAppCurrent]["password"] == appBefore {
		t.Error("the owner or app password was not rotated")
	}
	if h.vault.data[rotReaderCurrent]["password"] != readerBefore {
		t.Error("the read-only login was rotated under its replicas")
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
