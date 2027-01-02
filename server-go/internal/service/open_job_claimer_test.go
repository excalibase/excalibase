package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func openJobs(older, open bool, err error) *OpenJobClaimer {
	return &OpenJobClaimer{Inner: newInProcessOperationClaimer(), Open: func(context.Context, string) (bool, error) { return open, err },
		RefusesDelete: func(context.Context, string) (bool, error) { return false, nil },
		Older:         func(context.Context) (bool, error) { return older, nil }}
}

func TestAProjectWithAnOpenJobIsBusyForEveryOperation(t *testing.T) {
	ctx := context.Background()
	for _, op := range []ProjectOperation{OperationPause, OperationResume, OperationRotation, OperationRestore, OperationPublicPort, OperationSuspensionRestore, OperationMaintenance, OperationDeletionChange, "one somebody adds next month"} {
		c := openJobs(false, true, nil)
		if _, claimed, err := c.Claim(ctx, "p", op); claimed || err != nil {
			t.Errorf("%s runs beside an open job: %v", op, err)
		}
		if _, claimed, _ := c.Inner.Claim(ctx, "p", OperationQueue); !claimed {
			t.Errorf("%s kept the lease after its refusal", op)
		}
	}
	for _, op := range []ProjectOperation{OperationDeletion, OperationDeletionBack} {
		if release, claimed, err := openJobs(false, true, nil).Claim(ctx, "p", op); !claimed || err != nil || release == nil {
			t.Errorf("%s is refused: %v", op, err)
		}
	}
	silent := openJobs(false, false, errors.New("silent"))
	if _, claimed, err := silent.Claim(ctx, "p", OperationPause); claimed || err == nil {
		t.Error("not known counts as free")
	}
	if _, claimed, _ := silent.Inner.Claim(ctx, "p", OperationQueue); !claimed {
		t.Error("the lease was kept when the open job could not be looked for")
	}
	if _, claimed, err := openJobs(false, false, nil).Claim(ctx, "p", OperationPause); !claimed || err != nil {
		t.Errorf("a project without a job: %v", err)
	}
}

// The clicks themselves, with the project's real service: "delete now" and a restore while our database is older.
func TestDeleteNowAndRestoreAskTheGateFirst(t *testing.T) {
	ctx := context.Background()
	for _, older := range []bool{true, false} {
		h := newGraceHarness(t)
		if _, err := h.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
			t.Fatal(err)
		}
		h.svc.deletionClaimer = openJobs(older, false, nil)
		err := h.svc.DeleteNow(ctx, graceProject, DeprovisionOptions{})
		if gone := h.row(t) == nil; gone == older || errors.Is(err, ErrPlatformDatabaseOlder) != older {
			t.Errorf("older %v: gone %v, %v", older, gone, err)
		}
	}
	h := newGraceHarness(t)
	h.svc.deletionClaimer = openJobs(true, false, nil)
	if _, _, err := h.svc.holdProject(ctx, graceProject, OperationRestore, func(string, string) error { return nil }); !errors.Is(err, ErrPlatformDatabaseOlder) {
		t.Errorf("a restore into the same project: %v", err)
	}
}

func TestTheQueueTakesTheProjectsLeaseThoughItsJobIsOpen(t *testing.T) {
	ctx, c := context.Background(), openJobs(false, true, nil)
	release, held, busy, err := QueueLock(c.Inner)(ctx, "p")
	if err != nil || busy || !held(ctx) {
		t.Fatalf("busy %v, %v", busy, err)
	}
	if _, _, again, _ := QueueLock(c.Inner)(ctx, "p"); !again {
		t.Error("two at once")
	}
	release()
	if held(ctx) {
		t.Error("held after the release")
	}
}

// The clean-up of creates that were cut off goes by the lease, and nobody holds it while a create waits on the queue. With the
// open job in the way it leaves the project alone, and when the job has gone it cleans up. A server without this claimer takes
// the waiting create down: so this one is everywhere before the first create goes on the queue.
func TestAnOlderCleanUpMeetsAWaitingCreate(t *testing.T) {
	for name, claimer := range map[string]func(inner ProjectOperationClaimer) ProjectOperationClaimer{
		"asks the queue": func(inner ProjectOperationClaimer) ProjectOperationClaimer { return withJob(inner, true) },
		"the job ended":  func(inner ProjectOperationClaimer) ProjectOperationClaimer { return withJob(inner, false) },
		"an older one":   func(inner ProjectOperationClaimer) ProjectOperationClaimer { return inner },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCreateFixture(t)
			row := f.startCut(t, postgresCreate())
			f.dieAt(t, row, domain.StageWaitingForReady, true, true)
			f.svc.deletionClaimer = claimer(f.svc.deletionClaimer)
			f.svc.RecoverInterruptedCreates(context.Background())
			if torn := !f.mock.Namespaces[row.Namespace]; torn == (name == "asks the queue") {
				t.Errorf("the create was taken down: %v", torn)
			}
		})
	}
}

func withJob(inner ProjectOperationClaimer, open bool) *OpenJobClaimer {
	return &OpenJobClaimer{Inner: inner, Open: func(context.Context, string) (bool, error) { return open, nil }}
}

func TestAPromotionsKeyIsTheInnerClaimers(t *testing.T) {
	ctx, c := context.Background(), openJobs(false, true, nil)
	release, claimed, err := c.ClaimPromotionRunner(ctx, "p")
	if err != nil || !claimed {
		t.Fatalf("a promotion's own key beside an open job: %v, %v", claimed, err)
	}
	defer release()
	if _, again, _ := c.ClaimPromotionRunner(ctx, "p"); again {
		t.Error("two runs of one promotion")
	}
	if _, claimed, err := (&OpenJobClaimer{Inner: &heldClaimer{}}).ClaimPromotionRunner(ctx, "p"); claimed || err == nil {
		t.Error("a claimer that runs no promotions gave its key")
	}
}
