package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A restore that starts at the same moment holds the project's lease: the
// switch waits its turn and never writes the stopped row back over it.
func TestProtectionOfAStoppedRestoreIsNotWrittenOverARunningOne(t *testing.T) {
	svc, _, _ := builtReplicaSetup(t)
	row, err := svc.store.FindByProjectID(replicaSrcID)
	if err != nil {
		t.Fatal(err)
	}
	protected := true
	row.Status, row.CurrentStep, row.DeletionProtection = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped, &protected
	if err := svc.store.Update(row); err != nil {
		t.Fatal(err)
	}
	protection := func() bool {
		now, err := svc.store.FindByProjectID(replicaSrcID)
		if err != nil {
			t.Fatal(err)
		}
		return now.DeletionProtection != nil && *now.DeletionProtection
	}

	_, release, err := svc.holdProject(context.Background(), replicaSrcID, OperationRestore, admitInPlaceRestore)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetDeletionProtection(replicaSrcID, false); !errors.Is(err, storage.ErrProjectBusy) || !protection() {
		t.Fatalf("while a restore holds the project: %v", err)
	}
	release()
	if err := svc.SetDeletionProtection(replicaSrcID, false); err != nil || protection() {
		t.Fatalf("once it stopped: %v", err)
	}
	// The lease is given back.
	_, release, err = svc.holdProject(context.Background(), replicaSrcID, OperationRestore, admitInPlaceRestore)
	if err != nil {
		t.Fatal(err)
	}
	release()

	row, err = svc.store.FindByProjectID(replicaSrcID)
	if err != nil {
		t.Fatal(err)
	}
	row.CurrentStep = domain.RestoreStepReplacing
	if err := svc.store.Update(row); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetDeletionProtection(replicaSrcID, true); !errors.Is(err, storage.ErrProjectStatusChanged) || protection() {
		t.Fatalf("a restore past its stop: %v", err)
	}
}
