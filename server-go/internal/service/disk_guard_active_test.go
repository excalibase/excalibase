package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A project can stop being active between the pass that listed it and the write: it is then left alone.
func TestAProjectThatIsNoLongerActiveIsNotHeld(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	listed, err := lab.svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	stale := *listed
	listed.Status = string(domain.StatusPaused)
	if err := lab.svc.store.Update(listed); err != nil {
		t.Fatal(err)
	}
	_ = lab.guard.Check(context.Background(), &stale)
	lab.wantHeld(false)
	if len(lab.mock.ExecStdin) != 0 {
		t.Fatalf("it was written to: %v", lab.mock.ExecStdin)
	}
}
