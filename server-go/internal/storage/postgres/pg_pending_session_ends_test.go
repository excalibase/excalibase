//go:build integration

package postgres

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Bug 58: the queue of old sessions to end on late copies lives in the platform database.
func TestPendingSessionEnds_MergeListClearAndCascade(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	saveActivityProject(t, store, "pse-1")
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 123456000, time.UTC)
	t2 := t1.Add(5 * time.Minute)
	first := storage.PendingSessionEnd{ProjectID: "pse-1", Pod: "pse-1-postgres-3", Roles: []string{"b", "a"}, Position: "0/3000060", ResetAt: t1}
	second := storage.PendingSessionEnd{ProjectID: "pse-1", Pod: "pse-1-postgres-3", Roles: []string{"b", "c"}, Position: "0/4000000", ResetAt: t2}
	if err := store.SavePendingSessionEnd(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := store.SavePendingSessionEnd(ctx, second); err != nil {
		t.Fatal(err)
	}
	// An older write that lands late changes nothing but the role set.
	if err := store.SavePendingSessionEnd(ctx, first); err != nil {
		t.Fatal(err)
	}
	rows, err := store.PendingSessionEnds(ctx, "pse-1")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %v err %v", rows, err)
	}
	if want := storage.MergePendingSessionEnd(storage.MergePendingSessionEnd(first, second), first); !reflect.DeepEqual(rows[0], want) {
		t.Fatalf("stored %+v, want the merge %+v", rows[0], want)
	}
	if projects, _ := store.ProjectsWithPendingSessionEnds(ctx); !reflect.DeepEqual(projects, []string{"pse-1"}) {
		t.Fatalf("projects %v", projects)
	}
	// A clear by the first reset's time must not drop the second reset's row.
	if err := store.ClearPendingSessionEnd(ctx, "pse-1", "pse-1-postgres-3", t1); err != nil {
		t.Fatal(err)
	}
	if rows, _ := store.PendingSessionEnds(ctx, "pse-1"); len(rows) != 1 {
		t.Fatal("a newer row was cleared by an older reset's sweep")
	}
	if err := store.ClearPendingSessionEnd(ctx, "pse-1", "pse-1-postgres-3", t2); err != nil {
		t.Fatal(err)
	}
	if rows, _ := store.PendingSessionEnds(ctx, "pse-1"); len(rows) != 0 {
		t.Fatal("the row stayed after its own reset cleared it")
	}
	if err := store.SavePendingSessionEnd(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().ExecContext(ctx, `DELETE FROM database_instances WHERE project_id = 'pse-1'`); err != nil {
		t.Fatal(err)
	}
	if projects, _ := store.ProjectsWithPendingSessionEnds(ctx); len(projects) != 0 {
		t.Errorf("rows outlived their project: %v", projects)
	}
}
