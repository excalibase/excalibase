//go:build integration

package apphost_test

import (
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-946: the delete claim locks the database row FOR UPDATE, then looks for apps and sites. An app create
// reads that row FOR SHARE just before its insert, so one waits for the other: an app is never inserted
// under a database whose claim has already looked.
//
// Lock order, so nothing can deadlock: the claim takes the org lock, then the database row. A create takes its
// project's app lock, then (only with the budget gate on) the org lock, then the database row. The org lock
// always comes before the row, and the project's app lock is taken by no claim.
func TestPGAppStore_CreateWaitsForTheClaimAndThenRefusesALeavingProject(t *testing.T) {
	ensureProjects(t, "proj_leave_wait")
	s := newPGAppStore(t)
	claim, err := sharedDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = claim.Rollback() }()
	if _, err := claim.Exec(`SELECT 1 FROM database_instances WHERE project_id = 'proj_leave_wait' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- s.Create(sampleApp("proj_leave_wait", "app_leave", "late"), 5) }()
	select {
	case err := <-done:
		t.Fatalf("the create ran while the claim held the row: %v", err)
	case <-time.After(400 * time.Millisecond):
	}

	if _, err := claim.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = 'proj_leave_wait'`); err != nil {
		t.Fatal(err)
	}
	if err := claim.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, apphost.ErrProjectLeaving) {
		t.Fatalf("create after the claim: %v, want ErrProjectLeaving", err)
	}
	if got, _ := s.Get("proj_leave_wait", "app_leave"); got != nil {
		t.Fatal("an app was filed under a project being deleted")
	}
}

// The other order: a create that holds the row (FOR SHARE) makes the claim wait, and the claim then sees the app.
func TestPGAppStore_TheClaimWaitsForACreateInFlight(t *testing.T) {
	ensureProjects(t, "proj_leave_first")
	create, err := sharedDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = create.Rollback() }()
	if _, err := create.Exec(`SELECT 1 FROM database_instances WHERE project_id = 'proj_leave_first' FOR SHARE`); err != nil {
		t.Fatal(err)
	}
	claimed := make(chan error, 1)
	go func() {
		tx, err := sharedDB.Begin()
		if err != nil {
			claimed <- err
			return
		}
		defer func() { _ = tx.Rollback() }()
		_, err = tx.Exec(`SELECT 1 FROM database_instances WHERE project_id = 'proj_leave_first' FOR UPDATE`)
		claimed <- err
	}()
	select {
	case err := <-claimed:
		t.Fatalf("the claim ran while a create held the row: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	if err := create.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-claimed; err != nil {
		t.Fatalf("the claim after the create: %v", err)
	}
}

func TestPGAppStore_CreateRefusesAScheduledProject(t *testing.T) {
	ensureProjects(t, "proj_leave_sched")
	if _, err := sharedDB.Exec(`UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = 'proj_leave_sched'`); err != nil {
		t.Fatal(err)
	}
	if err := newPGAppStore(t).Create(sampleApp("proj_leave_sched", "app_s", "late"), 5); !errors.Is(err, apphost.ErrProjectLeaving) {
		t.Fatalf("got %v, want ErrProjectLeaving", err)
	}
}
