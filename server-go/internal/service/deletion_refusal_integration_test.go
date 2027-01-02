//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// EXC-946 on a real platform database: a delete or a cancel the store refuses has stopped and started nothing.

// addingClaimer adds a database to the project's container the first time the operation on claims the
// project: after the delete's early check and before the deletion is recorded. A test that uses it asks wasAsked
// before anything else, so that a claim under another name cannot pass for a refusal or hide one.
type addingClaimer struct {
	ProjectOperationClaimer
	add   func() error
	on    ProjectOperation
	added error
	done  bool
}

func (c *addingClaimer) wasAsked(t *testing.T) {
	t.Helper()
	if !c.done {
		t.Fatalf("nobody claimed the project for %q, so no database was added at that moment", c.on)
	}
	if c.added != nil {
		t.Fatalf("the add just before the stop: %v", c.added)
	}
}

func (c *addingClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	if op == c.on && !c.done {
		c.done = true
		c.added = c.add()
	}
	return c.ProjectOperationClaimer.Claim(ctx, projectID, op)
}

// askedForAndNotStopped is the moment between a delete's first check and its stop: the delete is asked for, the project runs.
func askedForAndNotStopped(pg *postgres.Store, projectID string) error {
	row, err := pg.FindByProjectID(projectID)
	if err != nil {
		return err
	}
	if row.DeletionScheduledAt == nil || row.Status != rowActive || row.PauseReason != "" {
		return fmt.Errorf("the delete is asked for at %v, the project is %s for %q", row.DeletionScheduledAt, row.Status, row.PauseReason)
	}
	return nil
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
			// Only the pause has this claimer, so the delete's own claims before it add nothing.
			claimer := &addingClaimer{ProjectOperationClaimer: claims, add: func() error {
				if err := askedForAndNotStopped(pg, legacy.ProjectID); err != nil {
					return err
				}
				_, err := svc.AddContainerDatabase(context.Background(), container.ID, testUser1, addRequestFor(svc, container.ID))
				return err
			}, on: OperationDeletion}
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

			claimer.wasAsked(t)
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
			if held, err := pg.DatabasesInProject(context.Background(), container.ID); err != nil || held != 2 {
				t.Fatalf("the project holds %d databases, %v, want the first and the added one", held, err)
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

	claimer.wasAsked(t)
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
