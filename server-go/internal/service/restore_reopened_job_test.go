package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1219: a restore that closed the database and could not open it again says so. Once it is open the job
// must not go on saying it is not, and must not say it is before that is confirmed.
func TestAJobStopsSayingTheDatabaseIsNotOpenOnceItIs(t *testing.T) {
	engines := map[string]func(*domain.DatabaseInstance){
		"postgres":   func(*domain.DatabaseInstance) {},
		"mysql":      func(p *domain.DatabaseInstance) { p.DBType = domain.MySQL },
		"documentdb": func(p *domain.DatabaseInstance) { p.DocumentDB = true },
	}
	for engine, shape := range engines {
		t.Run(engine+", the job fails before the reopening", func(t *testing.T) {
			closed := newClosedRestore(t, shape)
			closed.fail(t)
			if got := closed.said(t); got != RestoreWritesStillStopped {
				t.Fatalf("claimed open before the reopening: %q", got)
			}
			closed.reopen(t)
			closed.wantReopened(t)
		})
		t.Run(engine+", the job fails after the reopening", func(t *testing.T) {
			closed := newClosedRestore(t, shape)
			closed.reopen(t)
			closed.fail(t)
			closed.wantReopened(t)
		})
	}
}

type closedRestore struct {
	world *inPlaceWorld
	jobs  *fakeRestoreJobStore
	orch  *RestoreOrchestrator
}

func newClosedRestore(t *testing.T, shape func(*domain.DatabaseInstance)) closedRestore {
	t.Helper()
	project := inPlaceProject()
	shape(project)
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	project.FailureReason = RestoreWritesStillStopped
	world, _ := newInPlaceWorld(t, project)
	jobs := newOwnedJobs(nil)
	orch := NewRestoreOrchestrator(RestoreOrchestratorConfig{Jobs: jobs, Slots: &fixedSlots{}, Instances: world.instances})
	return closedRestore{world: world, jobs: jobs, orch: orch}
}

func (c closedRestore) fail(t *testing.T) {
	t.Helper()
	err := c.jobs.UpsertRestoreJob(context.Background(), &domain.RestoreJob{ID: "j", SourceProjectID: "proj-a",
		NewProjectID: "proj-a", Mode: domain.RestoreModeInPlace, Status: domain.RestoreStatusFailed,
		FailureReason: RestoreWritesStillStopped})
	if err != nil {
		t.Fatal(err)
	}
}

func (c closedRestore) reopen(t *testing.T) {
	t.Helper()
	row, err := c.world.instances.FindByProjectID("proj-a")
	if err != nil {
		t.Fatal(err)
	}
	row.Status, row.CurrentStep, row.FailureReason = string(domain.StatusActive), "", ""
	if err := c.world.instances.Update(row); err != nil {
		t.Fatal(err)
	}
}

func (c closedRestore) said(t *testing.T) string {
	t.Helper()
	job, err := c.orch.Get(context.Background(), "proj-a", "j")
	if err != nil {
		t.Fatal(err)
	}
	return job.FailureReason
}

func (c closedRestore) wantReopened(t *testing.T) {
	t.Helper()
	if got := c.said(t); got != restoreReopenedSaid {
		t.Errorf("job says %q", got)
	}
}

// A paused, pausing or resuming database was opened again and is not open now, so the job says only what the
// restore did.
func TestAJobOfAProjectPausedSinceDoesNotSayItsDatabaseIsOpen(t *testing.T) {
	for _, status := range []domain.ProvisioningStage{domain.StatusPausing, domain.StatusPaused, domain.StatusResuming} {
		closed := newClosedRestore(t, func(*domain.DatabaseInstance) {})
		closed.fail(t)
		closed.reopen(t)
		row, err := closed.world.instances.FindByProjectID("proj-a")
		if err != nil {
			t.Fatal(err)
		}
		row.Status = string(status)
		if err := closed.world.instances.Update(row); err != nil {
			t.Fatal(err)
		}
		if got := closed.said(t); got != "the restore did not start and nothing was changed." {
			t.Errorf("%s: job says %q", status, got)
		}
	}
}
