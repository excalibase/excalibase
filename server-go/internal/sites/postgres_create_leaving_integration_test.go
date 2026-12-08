//go:build integration

package sites_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sites"
)

// EXC-946: as for apps, a site create reads its database row FOR SHARE before the insert, so it waits for a
// delete claim (which holds the row FOR UPDATE) and then refuses a project that is leaving. Lock order: the
// claim takes the org lock then the row; a create takes its project's site lock then the row; no claim takes the
// site lock, and no create takes the org lock, so the two cannot deadlock.
func TestPostgresSiteCreateWaitsForTheClaimAndThenRefusesALeavingProject(t *testing.T) {
	ensureProjects(t, "proj-leave-wait")
	pool, err := platformDB(t).SeedDB()
	if err != nil {
		t.Fatal(err)
	}
	claim, err := pool.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = claim.Rollback() }()
	if _, err := claim.Exec(`SELECT 1 FROM database_instances WHERE project_id = 'proj-leave-wait' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	store := sites.NewPostgresStore(platformDB(t).DB())
	done := make(chan error, 1)
	go func() {
		done <- store.Create(context.Background(), newSite("leave-1", "proj-leave-wait", "leave-late"), 5, 0)
	}()
	select {
	case err := <-done:
		t.Fatalf("the create ran while the claim held the row: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	if _, err := claim.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = 'proj-leave-wait'`); err != nil {
		t.Fatal(err)
	}
	if err := claim.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, sites.ErrProjectNotServing) {
		t.Fatalf("create after the claim: %v, want ErrProjectNotServing", err)
	}
}
