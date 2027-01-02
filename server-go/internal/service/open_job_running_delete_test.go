package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A running project with an open job is deleted: the stop before it is the delete's own step and gets through as the delete does.
// A customer's own pause still waits for the job, and a job staff hold stops the delete before the database stops.
func TestARunningProjectIsDeletedBesideItsOpenJob(t *testing.T) {
	ctx := context.Background()
	for _, background := range []bool{false, true} {
		l := newGoesOnLab(t)
		held, c := true, openJobs(false, true, nil)
		c.RefusesDelete = func(context.Context, string) (bool, error) { return held, nil }
		l.svc.deletionClaimer, l.pauses.claimer = c, c
		if err := l.pauses.Pause(ctx, graceProject, domain.PauseReasonManual); !errors.Is(err, ErrProjectOperationRunning) {
			t.Errorf("a customer's pause beside the job: %v", err)
		}
		if err := l.pauses.PauseForDeletion(ctx, graceProject, nil); !errors.Is(err, ErrProjectOperationRunning) || l.row(t).Status != string(domain.StatusActive) {
			t.Errorf("the stop of a delete whose job staff hold: %v, left %s", err, l.row(t).Status)
		}
		held = false
		ask := l.svc.ScheduleDeletion
		if background {
			ask = l.svc.ScheduleDeletionInBackground
		}
		if _, err := ask(ctx, graceProject, DeprovisionOptions{}); err != nil {
			t.Errorf("in the background %v: %v", background, err)
		}
		if got := l.row(t).Status; got != string(domain.StatusPendingDeletion) {
			t.Errorf("in the background %v: left %s", background, got)
		}
	}
}

// Everything that removes or replaces a database is refused while ours is older, and "nobody can say" is told as that, not as older.
func TestWhatRemovesIsRefusedForTheRightReason(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		older       bool
		silent      error
		want, never error
	}{
		"older":     {older: true, want: ErrPlatformDatabaseOlder, never: ErrOlderNotKnown},
		"not known": {silent: errors.New("the cluster does not answer"), want: ErrOlderNotKnown, never: ErrPlatformDatabaseOlder},
	} {
		claimer := openJobs(false, false, nil)
		claimer.Older = func(context.Context) (bool, error) { return c.older, c.silent }
		refused := map[string]error{"before a stop": claimer.RefuseDeletion(ctx, "p")}
		for _, op := range []ProjectOperation{OperationDeletion, OperationDeletionChange, OperationRestore, OperationRollbackRetry, OperationMajorUpgrade, OperationRetryFailed} {
			_, claimed, err := claimer.Claim(ctx, "p", op)
			if refused[string(op)] = err; claimed {
				t.Errorf("%s, %s: got the project", name, op)
			}
		}
		for what, err := range refused {
			if !errors.Is(err, c.want) || errors.Is(err, c.never) {
				t.Errorf("%s, %s: %v", name, what, err)
			}
		}
		if _, claimed, err := claimer.Claim(ctx, "p", OperationPause); !claimed || err != nil {
			t.Errorf("%s: a pause removes nothing and is refused: %v", name, err)
		}
	}
}

// A click never waits long for the queue: each question it asks has a limit of seconds of its own.
func TestEveryQuestionToTheQueueHasALimit(t *testing.T) {
	asked := 0
	limited := func(ctx context.Context) {
		t.Helper()
		asked++
		if until, ok := ctx.Deadline(); !ok || time.Until(until) > 10*time.Second {
			t.Errorf("question %d may take until %v", asked, until)
		}
	}
	c := &OpenJobClaimer{Inner: newInProcessOperationClaimer(),
		Open:          func(ctx context.Context, _ string) (bool, error) { limited(ctx); return false, nil },
		RefusesDelete: func(ctx context.Context, _ string) (bool, error) { limited(ctx); return false, nil },
		Older:         func(ctx context.Context) (bool, error) { limited(ctx); return false, nil }}
	for _, op := range []ProjectOperation{OperationDeletion, OperationRestore} {
		release, claimed, err := c.Claim(context.Background(), "p", op)
		if err != nil || !claimed {
			t.Fatal(op, claimed, err)
		}
		release()
	}
	if err := c.RefuseDeletion(context.Background(), "p"); err != nil || asked != 6 {
		t.Errorf("%d questions, %v", asked, err)
	}
}

// The lease comes first: a job looked for before it could be saved right after the look, and both would run.
func TestTheLeaseComesBeforeTheLookForAJob(t *testing.T) {
	ctx, c := context.Background(), openJobs(false, false, nil)
	looked := 0
	look := func(ctx context.Context, project string) (bool, error) {
		looked++
		if _, claimed, _ := c.Inner.Claim(ctx, project, OperationQueue); claimed {
			t.Error("looked while nobody had the lease")
		}
		return false, nil
	}
	c.Open, c.RefusesDelete = look, look
	for _, op := range []ProjectOperation{OperationPause, OperationDeletion} {
		release, claimed, err := c.Claim(ctx, "p", op)
		if err != nil || !claimed {
			t.Fatal(op, err)
		}
		if _, again, err := c.Claim(ctx, "p", op); again || err != nil {
			t.Errorf("%s: twice at once, %v", op, err)
		}
		release()
	}
	if looked != 2 {
		t.Errorf("looked %d times, want once for each that got the lease", looked)
	}
}

// Our database may lack the last deploy: neither the daily sweep nor the room made after a build removes an image then.
func TestNoImageIsRemovedWhileTheDatabaseIsOlder(t *testing.T) {
	ctx := context.Background()
	for name, older := range map[string]RemovalGate{
		"older":     func(context.Context) (bool, error) { return true, nil },
		"not known": func(context.Context) (bool, error) { return false, errors.New("the cluster does not answer") },
		"all well":  func(context.Context) (bool, error) { return false, nil },
	} {
		well := name == "all well"
		sweeper, registry, _ := sweepFixture(t)
		sweeper.Older = older
		if _, err := sweeper.Sweep(ctx); (err == nil) != well || (len(registry.deleted) > 0) != well {
			t.Errorf("the sweep, %s: %v, removed %v", name, err, registry.deleted)
		}
		room, registry, _ := quotaFixture(t)
		room.Older = older
		if err := room.MakeRoom(ctx, sampleDeployApp().ProjectID, sweepDigest(5), 300); (err == nil) != well || (len(registry.deleted) > 0) != well {
			t.Errorf("room after a build, %s: %v, removed %v", name, err, registry.deleted)
		}
	}
}
