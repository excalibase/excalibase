//go:build integration

package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-1166 against a real platform database: the add ends in one write that turns the project ACTIVE with its
// database, and the plan budget admitted for that database stays recorded.
func TestAnAddedDatabaseKeepsItsReservationOnARealPlatformDatabase(t *testing.T) {
	pg := pgstore.New(t)
	svc, _ := containerServiceOn(t, pg)
	svc.SetBackgroundRunner(func(run func()) { run() })
	created := createWithoutDatabase(t, svc)

	if _, err := svc.AddDatabase(context.Background(), created.ProjectID, addPostgres()); err != nil {
		t.Fatalf("AddDatabase: %v", err)
	}

	var status string
	var noDatabase bool
	var copies int
	if err := pg.DB().QueryRow(`SELECT status, no_database, reserved_copies FROM database_instances WHERE project_id = $1`,
		created.ProjectID).Scan(&status, &noDatabase, &copies); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	if status != rowActive || noDatabase || copies == 0 {
		t.Fatalf("status=%s no_database=%v reserved_copies=%d; want ACTIVE with a database and its reservation", status, noDatabase, copies)
	}
}
