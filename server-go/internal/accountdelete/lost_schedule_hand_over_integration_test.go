//go:build integration

package accountdelete_test

import (
	"context"
	"slices"
	"testing"
)

// A schedule that lost its answer left its project off the queued list. The hand over finds it by its mark, as a
// cancel does, and protects it for the new owner.
func TestPostgres_HandOverFindsAListedProjectByItsMark(t *testing.T) {
	w := stuckWorld(t)
	w.exec(`UPDATE account_deletions SET queued_projects = array_remove(queued_projects, $1)`, projTeam)
	held, err := w.store.HeldProjects(context.Background(), alice, orgTeam)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held.Queued, []string{projUnnamed}) {
		t.Fatalf("unmarked and unqueued: held %v", held.Queued)
	}
	w.exec(`UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = $1`, projTeam)
	held, err = w.store.HeldProjects(context.Background(), alice, orgTeam)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held.Queued, []string{projTeam, projUnnamed}) || held.Names[projTeam] != "billing" {
		t.Fatalf("held %v %v", held.Queued, held.Names)
	}
	// What the cancel of the hand over does.
	w.exec(`UPDATE database_instances SET status = 'PAUSED' WHERE project_id = $1`, projTeam)
	claim := w.claim()
	if _, err := w.store.HandOverStuck(staffAsks(), claim, handStaff, orgTeam, bob); err != nil {
		t.Fatal(err)
	}
	if n := w.count(`SELECT count(*) FROM database_instances WHERE deletion_protection AND project_id IN ($1, $2)`, projTeam, projUnnamed); n != 2 {
		t.Fatalf("protected %d of 2", n)
	}
}
