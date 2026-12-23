//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/importrun"
)

func TestImportRunTable(t *testing.T) {
	store := testStore(t)
	runs, migrations := NewImportRunTable(store), NewMigrationHistoryTable(store)
	ctx := context.Background()
	now := &domain.UTCTime{Time: time.Now().UTC().Truncate(time.Second)}
	for _, id := range []string{"imp-1", "imp-2"} {
		if err := runs.Insert(ctx, importrun.Run{ID: id, ProjectID: "p", Status: importrun.Running, Table: id, StartedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	assertApartFromMigrations(t, runs, migrations)
	assertSettledOnce(t, runs)
}

// assertApartFromMigrations reads the two imports as imports only.
func assertApartFromMigrations(t *testing.T, runs *ImportRunTable, migrations *MigrationHistoryTable) {
	t.Helper()
	ctx := context.Background()
	recent, err := runs.Recent(ctx, "p", 1)
	if err != nil || len(recent) != 1 || recent[0].ID != "imp-2" || recent[0].ProjectID != "p" {
		t.Fatalf("recent = %+v %v", recent, err)
	}
	if got, err := runs.Get(ctx, "other", "imp-1"); err != nil || got != nil {
		t.Fatalf("another project read it: %+v %v", got, err)
	}
	// An import is never a migration: not listed, and not the migration reaper's to settle.
	if list, err := migrations.List(ctx, "p"); err != nil || len(list) != 0 {
		t.Fatalf("migration list = %+v %v", list, err)
	}
	if running, err := migrations.ListRunning(ctx); err != nil || len(running) != 0 {
		t.Fatalf("migration reaper sees %+v %v", running, err)
	}
	if running, err := runs.Running(ctx); err != nil || len(running) != 2 || running[0].ProjectID != "p" {
		t.Fatalf("running = %+v %v", running, err)
	}
}

// assertSettledOnce takes imp-1 from its transaction to its one settlement.
func assertSettledOnce(t *testing.T, runs *ImportRunTable) {
	t.Helper()
	ctx := context.Background()
	if ok, err := runs.SetTx(ctx, "p", "imp-1", "77"); err != nil || !ok {
		t.Fatalf("set tx %v %v", ok, err)
	}
	if ok, err := runs.Heartbeat(ctx, "p", "imp-1", time.Now()); err != nil || !ok {
		t.Fatalf("heartbeat %v %v", ok, err)
	}
	stale := importrun.Run{ID: "imp-1", ProjectID: "p", Status: importrun.Failed}
	if ok, err := runs.Settle(ctx, stale); err != nil || ok {
		t.Fatalf("a settler that missed the transaction won: %v %v", ok, err)
	}
	final := importrun.Run{ID: "imp-1", ProjectID: "p", Status: importrun.Completed, TxID: "77", Rows: 3}
	if ok, err := runs.Settle(ctx, final); err != nil || !ok {
		t.Fatalf("settle %v %v", ok, err)
	}
	if ok, _ := runs.Settle(ctx, final); ok {
		t.Fatal("settled twice")
	}
	if ok, _ := runs.SetTx(ctx, "p", "imp-1", "78"); ok {
		t.Fatal("a settled run took a transaction")
	}
	if got, err := runs.Get(ctx, "p", "imp-1"); err != nil || got.Status != importrun.Completed || got.Rows != 3 || got.ProjectID != "p" {
		t.Fatalf("get = %+v %v", got, err)
	}
}

// An import's record goes with its project, and only with its project (EXC-1179).
func TestImportRunsGoWithTheirProject(t *testing.T) {
	store := testStore(t)
	runs := NewImportRunTable(store)
	ctx := context.Background()
	now := &domain.UTCTime{Time: time.Now().UTC().Truncate(time.Second)}
	for _, project := range []string{"gone", "kept"} {
		if err := store.Create(&domain.DatabaseInstance{ProjectID: project, Status: "ACTIVE"}); err != nil {
			t.Fatal(err)
		}
		if err := runs.Insert(ctx, importrun.Run{ID: "imp-1", ProjectID: project, Status: importrun.Completed, StartedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Delete("gone"); err != nil {
		t.Fatal(err)
	}
	for project, want := range map[string]int{"gone": 0, "kept": 1} {
		got, err := runs.Recent(ctx, project, 10)
		if err != nil || len(got) != want {
			t.Errorf("%s: %d import records (%v), want %d", project, len(got), err, want)
		}
	}
}

func TestAnImportIsMarkedAcceptedWhileItRuns(t *testing.T) {
	runs := NewImportRunTable(testStore(t))
	ctx := context.Background()
	for id, status := range map[string]importrun.Status{"imp-running": importrun.Running, "imp-done": importrun.Completed} {
		if err := runs.Insert(ctx, importrun.Run{ID: id, ProjectID: "marked", Status: status, Table: id}); err != nil {
			t.Fatal(err)
		}
		marked, err := runs.MarkAccepted(ctx, "marked", id)
		if err != nil || marked != (status == importrun.Running) {
			t.Fatalf("%s: marked %v %v", id, marked, err)
		}
		got, err := runs.Get(ctx, "marked", id)
		if err != nil || got.Accepted != marked || got.Table != id {
			t.Fatalf("%s: %+v %v", id, got, err)
		}
	}
}

func TestAnUnsettledImportIsFoundByItsTable(t *testing.T) {
	runs := NewImportRunTable(testStore(t))
	ctx := context.Background()
	for i, run := range []importrun.Run{
		{ID: "imp-1", ProjectID: "u", Status: importrun.Running, Schema: "public", Table: "people"},
		{ID: "imp-2", ProjectID: "u", Status: importrun.Completed, Schema: "public", Table: "orders"},
	} {
		if err := runs.Insert(ctx, run); err != nil {
			t.Fatal(i, err)
		}
	}
	for _, c := range []struct {
		project, schema, table string
		want                   bool
	}{{"u", "public", "people", true}, {"u", "public", "orders", false}, {"u", "other", "people", false}, {"v", "public", "people", false}} {
		if got, err := runs.Unsettled(ctx, c.project, c.schema, c.table); err != nil || got != c.want {
			t.Fatalf("%+v: %v %v", c, got, err)
		}
	}
	if marked, err := runs.MarkChecking(ctx, "u", "imp-1"); err != nil || !marked {
		t.Fatal(marked, err)
	}
	got, err := runs.Get(ctx, "u", "imp-1")
	if err != nil || !got.Accepted || !got.Checking || got.Table != "people" {
		t.Fatalf("%+v %v", got, err)
	}
}
