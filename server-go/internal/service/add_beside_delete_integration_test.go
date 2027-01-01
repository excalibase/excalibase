//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

const addRounds = 60

func databaseRow(id string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: id, ProjectName: id, DatabaseName: id, OrgID: "org1", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeK8s, Namespace: "org1-" + id, Status: "ACTIVE"}
}

func addTo(pg *postgres.Store, inst *domain.DatabaseInstance, container string) error {
	return pg.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		_, err := w.InsertContainerDatabase(context.Background(), inst, container, true)
		return err
	})
}

func containerOf(t *testing.T, pg *postgres.Store, id string) string {
	t.Helper()
	p, err := pg.ProjectForDatabase(context.Background(), id)
	if err != nil || p == nil {
		t.Fatalf("container of %s: %v", id, err)
	}
	return p.ID
}

// addedBeside counts what an add and the removal of a sibling did to one another.
type addedBeside struct{ deadlocks, others, left int }

func (a *addedBeside) count(t *testing.T, pg *postgres.Store, removed string, errs ...error) {
	t.Helper()
	for _, err := range errs {
		switch {
		case err != nil && strings.Contains(err.Error(), "deadlock"):
			a.deadlocks++
		case err != nil:
			a.others++
			t.Log(err)
		}
	}
	if row, _ := pg.FindByProjectID(removed); row != nil {
		a.left++
	}
}

func (a *addedBeside) verdict(t *testing.T) {
	t.Helper()
	if *a != (addedBeside{}) {
		t.Errorf("%d rounds: deadlocks %d, other errors %d, rows left %d", addRounds, a.deadlocks, a.others, a.left)
	}
}

// failingSchedules runs what happens at the same moment, then refuses, so the restore's clean-up starts.
type failingSchedules struct{ meanwhile func(projectID string) }

func (f failingSchedules) Register(_ context.Context, s *domain.BackupSchedule) error {
	f.meanwhile(s.ProjectID)
	return errors.New("the schedule could not be saved")
}

func (failingSchedules) Unregister(context.Context, string) error { return nil }

// A restore fails after its row is written, and a database is added to the project while the clean-up removes the row.
func TestADatabaseAddedBesideACleanUpHasNoDeadlock(t *testing.T) {
	pg := pgstore.New(t)
	svc := &ProvisioningService{store: pg}
	svc.SetOrgStore(testOrgs())
	seen := addedBeside{}
	for i := range addRounds {
		cleanUpBesideAnAdd(t, svc, pg, i, &seen)
	}
	seen.verdict(t)
}

func cleanUpBesideAnAdd(t *testing.T, svc *ProvisioningService, pg *postgres.Store, round int, seen *addedBeside) {
	t.Helper()
	restored, added := fmt.Sprintf("r%d", round), fmt.Sprintf("s%d", round)
	done := make(chan error, 1)
	svc.SetBackupSchedules(failingSchedules{meanwhile: func(id string) {
		container := containerOf(t, pg, id)
		go func() { done <- addTo(pg, databaseRow(added), container) }()
	}})
	inst := databaseRow(restored)
	inst.BackupSchedule, inst.BackupEnabled = "0 3 * * *", boolPtr(true)
	inst.DeploymentMode = domain.ModeDocker // a single host: the platform runs its backups
	pc := provisioner.NewProvisionContext(nil, nil)
	err := svc.writeRegisteredRow(context.Background(), inst, RegistrationOptions{}, pc)
	if err == nil || !strings.Contains(err.Error(), "could not be saved") {
		t.Fatalf("the restore did not fail at its schedule: %v", err)
	}
	cleanUp := rolledBack(pc)
	late := <-done
	if errors.Is(late, storage.ErrContainerNotFound) {
		late = nil // the clean-up was first: there is no project left to add to
	}
	seen.count(t, pg, restored, cleanUp, late)
	// A row left behind was counted above; both go, for the free plan's one slot in the next round.
	if err := errors.Join(removeIfThere(pg, restored), pg.Delete(added)); err != nil {
		t.Fatal(err)
	}
}

func rolledBack(pc *provisioner.ProvisionContext) (all error) {
	for _, result := range pc.Rollback(context.Background()) {
		if result.Error != "" {
			all = errors.Join(all, errors.New(result.Error))
		}
	}
	return all
}

func removeIfThere(pg *postgres.Store, id string) error {
	if row, _ := pg.FindByProjectID(id); row == nil {
		return nil
	}
	return pg.Delete(id)
}

// The same store call as every other removal, also for a row that is marked for its delete.
func TestADatabaseAddedBesideAnOrdinaryDeleteHasNoDeadlock(t *testing.T) {
	for _, marked := range []bool{false, true} {
		t.Run(fmt.Sprintf("marked=%t", marked), func(t *testing.T) {
			pg := pgstore.New(t)
			seen := addedBeside{}
			for i := range addRounds {
				removeBesideAnAdd(t, pg, i, marked, &seen)
			}
			seen.verdict(t)
		})
	}
}

func removeBesideAnAdd(t *testing.T, pg *postgres.Store, round int, marked bool, seen *addedBeside) {
	t.Helper()
	first, second, third := fmt.Sprintf("a%d", round), fmt.Sprintf("b%d", round), fmt.Sprintf("c%d", round)
	if err := pg.Create(databaseRow(first)); err != nil {
		t.Fatal(err)
	}
	container := containerOf(t, pg, first)
	if err := addTo(pg, databaseRow(second), container); err != nil {
		t.Fatal(err)
	}
	if marked {
		if _, err := pg.BeginDeletion(second, nil); err != nil {
			t.Fatal(err)
		}
	}
	added := make(chan error, 1)
	go func() { added <- addTo(pg, databaseRow(third), container) }()
	removed := pg.Delete(second)
	seen.count(t, pg, second, removed, <-added)
}
