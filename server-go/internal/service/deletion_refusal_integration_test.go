//go:build integration

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-946 on a real platform database: a delete or a cancel the store refuses has stopped and started nothing.

// addingClaimer adds a database to the project's container the first time the operation on claims the
// project: after the delete's early check and before the deletion is recorded.
type addingClaimer struct {
	ProjectOperationClaimer
	add   func() error
	on    ProjectOperation
	added error
	done  bool
}

func (c *addingClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	if op == c.on && !c.done {
		c.done = true
		c.added = c.add()
	}
	return c.ProjectOperationClaimer.Claim(ctx, projectID, op)
}

func TestADeletionRefusedForADatabaseAddedBeforeItsPauseLeavesTheAppsAndSitesAlone(t *testing.T) {
	schedules := map[string]func(*ProvisioningService, string) error{
		"answered after the stop": func(svc *ProvisioningService, id string) error {
			_, err := svc.ScheduleDeletion(context.Background(), id, DeprovisionOptions{})
			return err
		},
		"answered once the stop starts": func(svc *ProvisioningService, id string) error {
			_, err := svc.ScheduleDeletionInBackground(context.Background(), id, DeprovisionOptions{})
			return err
		},
	}
	for name, schedule := range schedules {
		t.Run(name, func(t *testing.T) {
			svc, pg, _, legacy, container := legacyBeingScheduled(t, false)
			claims := newInProcessOperationClaimer()
			svc.SetOperationClaimer(claims)
			claimer := &addingClaimer{ProjectOperationClaimer: claims, add: func() error {
				_, err := svc.AddContainerDatabase(context.Background(), container.ID, testUser1, addRequestFor(svc, container.ID))
				return err
			}, on: OperationPause}
			dbPauser := &fakePauser{}
			pauses := NewPauseService(PauseServiceConfig{
				Instances: pg,
				Pausers:   map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: dbPauser, domain.ModeDocker: dbPauser},
				Backups:   &fakeBackupTrigger{},
				Claimer:   claimer,
			})
			pauses.SetBackgroundRunner(func(run func()) { run() })
			svc.SetDeletionPauser(pauses)
			stopper := &recordingStopper{pauser: &stoppingPauser{}}
			router := &recordingSiteRouter{pauser: &stoppingPauser{}}
			svc.SetProjectWorkloadStopper(stopper)
			svc.SetSiteRouter(router)

			err := schedule(svc, legacy.ProjectID)

			if claimer.added != nil {
				t.Fatalf("the add before the pause: %v", claimer.added)
			}
			if !errors.Is(err, ErrDatabaseHoldsProjectApps) {
				t.Fatalf("schedule: got %v, want ErrDatabaseHoldsProjectApps", err)
			}
			if len(stopper.stops) != 0 || len(router.unrouted) != 0 || dbPauser.pauseCalls != 0 {
				t.Fatalf("a refused delete stopped apps %v, unrouted sites %v, paused the database %d times",
					stopper.stops, router.unrouted, dbPauser.pauseCalls)
			}
			row, _ := pg.FindByProjectID(legacy.ProjectID)
			if row.Status != rowActive || row.PauseReason != "" {
				t.Fatalf("first database %s (pause reason %q), want it ACTIVE as it was", row.Status, row.PauseReason)
			}
		})
	}
}

func TestADeletionOfAnOpenUpgradeRefusedForADatabaseAddedBeforeItsStopLeavesEverythingRunning(t *testing.T) {
	svc, pg, _, legacy, container := legacyBeingScheduled(t, false)
	if _, err := pg.DB().Exec(`UPDATE database_instances SET status = 'UPGRADING', current_step = $2 WHERE project_id = $1`,
		legacy.ProjectID, domain.MajorUpgradeStepWaiting); err != nil {
		t.Fatal(err)
	}
	claimer := &addingClaimer{ProjectOperationClaimer: newInProcessOperationClaimer(), add: func() error {
		_, err := svc.AddContainerDatabase(context.Background(), container.ID, testUser1, addRequestFor(svc, container.ID))
		return err
	}, on: OperationDeletion}
	svc.SetOperationClaimer(claimer)
	upgrades := &stoppingPauser{store: pg}
	svc.SetDeletionPauser(upgrades)
	stopper := &recordingStopper{pauser: upgrades}
	router := &recordingSiteRouter{pauser: upgrades}
	svc.SetProjectWorkloadStopper(stopper)
	svc.SetSiteRouter(router)

	_, err := svc.ScheduleDeletion(context.Background(), legacy.ProjectID, DeprovisionOptions{})

	if claimer.added != nil {
		t.Fatalf("the add before the stop: %v", claimer.added)
	}
	if !errors.Is(err, ErrDatabaseHoldsProjectApps) {
		t.Fatalf("schedule: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
	if len(stopper.stops) != 0 || len(router.unrouted) != 0 || len(upgrades.upgradeStops) != 0 {
		t.Fatalf("a refused delete stopped apps %v, unrouted sites %v, stopped the upgrade %v",
			stopper.stops, router.unrouted, upgrades.upgradeStops)
	}
	row, _ := pg.FindByProjectID(legacy.ProjectID)
	if row.Status != string(domain.StatusUpgrading) || row.PauseReason != "" {
		t.Fatalf("first database %s (pause reason %q), want its upgrade left as it was", row.Status, row.PauseReason)
	}
}

func TestACancelRefusedWhileTheProjectsOwnDatabaseIsDeletedStartsNothing(t *testing.T) {
	svc, pg, _, legacy, container := legacyBeingScheduled(t, false)
	second := addToContainer(t, svc, container.ID)
	unprotect(t, pg, second.ProjectID)
	scheduleDue(t, pg, second.ProjectID, svc.deletionClock().Add(time.Hour))
	if _, err := pg.DB().Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, legacy.ProjectID); err != nil {
		t.Fatal(err)
	}
	stopper := &recordingStopper{pauser: &stoppingPauser{}}
	router := &recordingSiteRouter{pauser: &stoppingPauser{}}
	svc.SetProjectWorkloadStopper(stopper)
	svc.SetSiteRouter(router)

	err := svc.CancelDeletion(context.Background(), second.ProjectID)

	if !errors.Is(err, storage.ErrProjectDeleting) {
		t.Fatalf("cancel: got %v, want ErrProjectDeleting", err)
	}
	if len(stopper.restarts) != 0 || len(router.routed) != 0 {
		t.Fatalf("a refused cancel restarted the runtime %v and routed the sites %v", stopper.restarts, router.routed)
	}
	row, _ := pg.FindByProjectID(second.ProjectID)
	if row.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("status %s, want the sibling still scheduled", row.Status)
	}
}
