package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1111b: a typed confirmation deletes a project now, at the start or while its 7 days run, backups included.

func TestDeleteNowSkipsTheGraceAndPurgesBackups(t *testing.T) {
	h := newGraceHarness(t)

	if err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("DeleteNow: %v", err)
	}
	if h.row(t) != nil {
		t.Fatal("an ACTIVE project asked to go now has no grace period: its row must be gone")
	}
	if len(h.pauser.calls) != 0 {
		t.Fatalf("nothing is paused or backed up for a project that goes now: %v", h.pauser.calls)
	}
	if len(h.deleter.remaining()) != 0 {
		t.Fatal("delete now deletes the backups too")
	}
	if _, kept := h.retained.Items[graceProject]; kept {
		t.Fatal("deleted backups leave nothing to retain")
	}
}

func TestDeleteNowEndsAGracePeriodAlreadyRunning(t *testing.T) {
	h := newGraceHarness(t)
	ctx := context.Background()
	if _, err := h.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if row := h.row(t); row == nil || row.DeletionDeleteBackups {
		t.Fatalf("setup: want a pending deletion that keeps backups, got %+v", row)
	}

	stopper := &recordingStopper{pauser: h.pauser, statusAt: func() string { return h.row(t).Status }}
	h.svc.SetProjectWorkloadStopper(stopper)

	if err := h.svc.DeleteNow(ctx, graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("DeleteNow: %v", err)
	}
	requireOneStopWhileDeleting(t, stopper)
	if h.row(t) != nil {
		t.Fatal("the pending project must be gone before its due date")
	}
	if len(h.deleter.remaining()) != 0 {
		t.Fatal("backups kept by the first choice are deleted by the second")
	}
	if _, kept := h.retained.Items[graceProject]; kept {
		t.Fatal("no retained-backup record may be left behind")
	}
}

func TestDeleteNowStopsTheProjectsAppsFirst(t *testing.T) {
	h := newGraceHarness(t)
	stopper := &recordingStopper{pauser: h.pauser}
	h.svc.SetProjectWorkloadStopper(stopper)

	if err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(stopper.stops) != 1 || stopper.stops[0] != graceProject {
		t.Fatalf("apps stopped = %v, want one stop of %s before the teardown", stopper.stops, graceProject)
	}
}

func TestDeleteNowRefusesAProtectedProjectAndStopsNothing(t *testing.T) {
	h := newGraceHarness(t)
	stopper := &recordingStopper{pauser: h.pauser}
	h.svc.SetProjectWorkloadStopper(stopper)
	row := h.row(t)
	on := true
	row.DeletionProtection = &on
	_ = h.store.Update(row)

	err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{})
	if !errors.Is(err, ErrDeletionProtected) {
		t.Fatalf("got %v, want ErrDeletionProtected", err)
	}
	if h.row(t) == nil || h.row(t).Status != "ACTIVE" || len(stopper.stops) != 0 {
		t.Fatalf("a protected project keeps running: row %+v, stops %v", h.row(t), stopper.stops)
	}
}

func TestDeleteNowWithoutABackupPurgerRefusesBeforeStoppingAnything(t *testing.T) {
	h := newGraceHarness(t)
	stopper := &recordingStopper{pauser: h.pauser}
	h.svc.SetProjectWorkloadStopper(stopper)
	h.svc.SetBackupPurger(nil)

	err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{})
	if !errors.Is(err, ErrBackupPurgeNotConfigured) {
		t.Fatalf("got %v, want ErrBackupPurgeNotConfigured", err)
	}
	if h.row(t) == nil || len(stopper.stops) != 0 {
		t.Fatal("the promise to delete the backups cannot be kept: nothing is touched")
	}
}

// requireOneStopWhileDeleting asks that the project was stopped once, and only after its deletion was recorded.
func requireOneStopWhileDeleting(t *testing.T, stopper *recordingStopper) {
	t.Helper()
	if !slices.Equal(stopper.stops, []string{graceProject}) || !slices.Equal(stopper.statuses, []string{string(domain.StatusDeleting)}) {
		t.Fatalf("stops %v while the project read %v, want one stop of %s while DELETING", stopper.stops, stopper.statuses, graceProject)
	}
}

// EXC-1542: a project whose deletion is not recorded keeps running, whatever ends the request before that.
func TestDeleteNowIsRecordedBeforeAnythingStops(t *testing.T) {
	t.Run("answered at the end", func(t *testing.T) {
		h, stopper := newStoppingGrace(t)
		if err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
			t.Fatal(err)
		}
		requireOneStopWhileDeleting(t, stopper)
	})
	t.Run("answered once recorded", func(t *testing.T) {
		h, stopper := newStoppingGrace(t)
		var teardown func()
		h.svc.SetBackgroundRunner(func(run func()) { teardown = run })
		row, err := h.svc.DeleteNowInBackground(context.Background(), graceProject, DeprovisionOptions{})
		if err != nil || row == nil || row.Status != string(domain.StatusDeleting) {
			t.Fatalf("answer = %+v, %v; want the project DELETING", row, err)
		}
		if len(stopper.stops) != 0 {
			t.Fatalf("the answer waited for the stop of %v", stopper.stops)
		}
		teardown()
		requireOneStopWhileDeleting(t, stopper)
	})
}

func TestDeleteNowOfABusyProjectStopsNothing(t *testing.T) {
	h, stopper := newStoppingGrace(t)
	release, claimed, err := h.svc.claimer().Claim(context.Background(), graceProject, OperationPause)
	if err != nil || !claimed {
		t.Fatalf("setup: claimed %t, %v", claimed, err)
	}
	defer release()

	err = h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{})
	if !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("got %v, want ErrProjectOperationRunning", err)
	}
	if len(stopper.stops) != 0 || h.row(t).Status != string(domain.StatusActive) {
		t.Fatalf("a refused delete stopped %v and left the project %s", stopper.stops, h.row(t).Status)
	}
}

// heedingClaimer gives no lease to a caller who has gone, as the lease of a real platform database does.
type heedingClaimer struct{ ProjectOperationClaimer }

func (c heedingClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	return c.ProjectOperationClaimer.Claim(ctx, projectID, op)
}

func TestDeleteNowWhoseCallerHangsUpStopsNothing(t *testing.T) {
	h, stopper := newStoppingGrace(t)
	h.svc.SetOperationClaimer(heedingClaimer{newInProcessOperationClaimer()})
	ctx, hangUp := context.WithCancel(context.Background())
	hangUp()

	if err := h.svc.DeleteNow(ctx, graceProject, DeprovisionOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want the caller's own end", err)
	}
	if len(stopper.stops) != 0 || h.row(t).Status != string(domain.StatusActive) {
		t.Fatalf("a delete nobody recorded stopped %v and left the project %s", stopper.stops, h.row(t).Status)
	}
}

func TestDeleteNowGoesOnWhenItsAppsDoNotStop(t *testing.T) {
	h, stopper := newStoppingGrace(t)
	stopper.stopErr = errors.New("apps would not stop")

	if err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("DeleteNow: %v", err)
	}
	requireOneStopWhileDeleting(t, stopper)
	if h.row(t) != nil || len(h.deleter.remaining()) != 0 {
		t.Fatal("apps that do not stop go with the project: its row and its backups must be gone")
	}
}

// The public port may not be released for a while; the project reads DELETING and must not answer meanwhile.
func TestDeleteNowStopsTheAppsThoughThePublicPortIsNotReleased(t *testing.T) {
	h, stopper := newStoppingGrace(t)
	h.svc.SetPublicEndpointReconciler(&endpointRecorder{log: new([]string), releaseErr: errors.New("no answer")})

	if err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{}); err == nil {
		t.Fatal("a port that is not released ends the teardown with its error")
	}
	requireOneStopWhileDeleting(t, stopper)
	if row := h.row(t); row == nil || row.DeletionStep != domain.DeletionStepReleaseEndpoint {
		t.Fatalf("row %+v, want it kept with the step that failed", row)
	}
}

// A plain delete refused as busy leaves its request on the running project; that does not mean it was stopped.
func TestDeleteNowAfterARefusedPlainDeleteStopsTheApps(t *testing.T) {
	h, stopper := newStoppingGrace(t)
	h.pauser.err = ErrProjectOperationRunning
	if _, err := h.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("setup: got %v, want ErrProjectOperationRunning", err)
	}
	if row := h.row(t); row.Status != string(domain.StatusActive) || row.DeletionScheduledAt == nil || len(stopper.stops) != 0 {
		t.Fatalf("setup: row %s asked for at %v, stops %v; want it running with the request on it", row.Status, row.DeletionScheduledAt, stopper.stops)
	}
	h.pauser.err = nil

	if err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	requireOneStopWhileDeleting(t, stopper)
}

func TestOnlyADeleteWithItsBackupsStopsFirst(t *testing.T) {
	workloads := &ProvisioningService{workloads: &recordingStopper{}}
	sites := &ProvisioningService{siteRouter: &recordingSiteRouter{}}
	for name, svc := range map[string]*ProvisioningService{"apps": workloads, "sites only": sites} {
		if steps := svc.deletionSteps(true); steps[0].name != domain.DeletionStepStopWorkloads {
			t.Errorf("%s: steps %v, want the stop first", name, stepNames(steps))
		}
		if steps := stepNames(svc.deletionSteps(false)); strings.Contains(steps, domain.DeletionStepStopWorkloads) {
			t.Errorf("%s: steps %v; a delete that keeps the backups has no early stop", name, steps)
		}
	}
	if steps := stepNames((&ProvisioningService{}).deletionSteps(true)); strings.Contains(steps, domain.DeletionStepStopWorkloads) {
		t.Errorf("steps %v with nothing to stop", steps)
	}
}

func TestDeleteNowOfAMissingProjectIsNotFound(t *testing.T) {
	h := newGraceHarness(t)
	if err := h.svc.DeleteNow(context.Background(), "nope", DeprovisionOptions{}); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("got %v, want ErrProjectNotFound", err)
	}
}

func TestDeleteNowInBackgroundAnswersDeletingThenTheTeardownEndsIt(t *testing.T) {
	h := newGraceHarness(t)
	runs := []func(){}
	h.svc.SetBackgroundRunner(func(run func()) { runs = append(runs, run) })

	row, err := h.svc.DeleteNowInBackground(context.Background(), graceProject, DeprovisionOptions{})
	if err != nil || row == nil || row.Status != string(domain.StatusDeleting) {
		t.Fatalf("answer = %+v, %v; want the project DELETING", row, err)
	}
	if len(runs) != 1 {
		t.Fatalf("teardown runs = %d, want 1 started", len(runs))
	}
	runs[0]()
	if h.row(t) != nil || len(h.deleter.remaining()) != 0 {
		t.Fatal("the teardown removes the row and the backups")
	}
}

// The default is untouched: a plain DELETE still waits the 7 days and keeps the backups.
func TestAPlainDeleteStillWaitsSevenDaysAfterDeleteNowExists(t *testing.T) {
	h := newGraceHarness(t)
	scheduled, err := h.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	if err != nil || scheduled == nil || scheduled.DeletionDueAt == nil {
		t.Fatalf("got %v, %v; want a scheduled project", scheduled, err)
	}
	if !scheduled.DeletionDueAt.Equal(h.now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("due %v, want 7 days out", scheduled.DeletionDueAt)
	}
	if len(h.deleter.remaining()) != 1 {
		t.Fatal("a plain delete keeps the backups")
	}
}
