//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func migrationRow(project, id, sql string) domain.MigrationRecord {
	return domain.MigrationRecord{ProjectID: project, ID: id, SQL: sql, Status: "APPLIED"}
}

func TestMigrationHistoryTable_InsertRefusesATakenIDAndNeverReplaces(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	if ok, err := table.Insert(ctx, migrationRow("p", "m1", "first")); err != nil || !ok {
		t.Fatalf("first insert = %v, %v", ok, err)
	}
	if ok, err := table.Insert(ctx, migrationRow("p", "m1", "second")); err != nil || ok {
		t.Fatalf("a taken id = %v, %v; want false, nil", ok, err)
	}
	got, _ := table.List(ctx, "p")
	if len(got) != 1 || got[0].SQL != "first" {
		t.Fatalf("list = %+v", got)
	}
}

func TestMigrationHistoryTable_ListIsScopedToTheProjectAndInIDOrder(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	for _, r := range []domain.MigrationRecord{migrationRow("p", "m3", "c"), migrationRow("p", "m1", "a"), migrationRow("p", "m2", "b"), migrationRow("other", "m0", "x")} {
		if _, err := table.Insert(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := table.List(ctx, "p")
	if err != nil || len(got) != 3 || got[0].ID != "m1" || got[1].ID != "m2" || got[2].ID != "m3" {
		t.Fatalf("list = %+v, %v", got, err)
	}
	if none, _ := table.List(ctx, "absent"); none == nil || len(none) != 0 {
		t.Fatalf("an unknown project lists %#v, want an empty list", none)
	}
}

func TestMigrationHistoryTable_TwoReplicasShareOneHistory(t *testing.T) {
	store := testStore(t)
	replicaA, replicaB := NewMigrationHistoryTable(store), NewMigrationHistoryTable(store)
	ctx := context.Background()
	if _, err := replicaA.Insert(ctx, migrationRow("p", "from-a", "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := replicaB.Insert(ctx, migrationRow("p", "from-b", "b")); err != nil {
		t.Fatal(err)
	}
	for name, replica := range map[string]*MigrationHistoryTable{"A": replicaA, "B": replicaB} {
		if got, _ := replica.List(ctx, "p"); len(got) != 2 {
			t.Errorf("replica %s sees %+v, want both records", name, got)
		}
	}
}

func TestMigrationHistoryTable_ImportAllIsIdempotentAndKeepsWhatIsThere(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	if _, err := table.Insert(ctx, migrationRow("p", "m1", "kept")); err != nil {
		t.Fatal(err)
	}
	batch := []domain.MigrationRecord{migrationRow("p", "m1", "from-file"), migrationRow("p", "m2", "new"), migrationRow("q", "m1", "other")}
	if n, err := table.ImportAll(ctx, batch); err != nil || n != 2 {
		t.Fatalf("first import = %d, %v; want 2", n, err)
	}
	if n, err := table.ImportAll(ctx, batch); err != nil || n != 0 {
		t.Fatalf("second import = %d, %v; want 0", n, err)
	}
	if got, _ := table.List(ctx, "p"); len(got) != 2 || got[0].SQL != "kept" {
		t.Fatalf("list = %+v", got)
	}
}

func TestMigrationHistoryTable_ReplaceAllSwapsTheWholeHistoryAndLeavesOthersAlone(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	_, _ = table.Insert(ctx, migrationRow("dst", "stale", "x"))
	_, _ = table.Insert(ctx, migrationRow("src", "m1", "a"))
	if err := table.ReplaceAll(ctx, "dst", []domain.MigrationRecord{migrationRow("src", "m1", "a")}); err != nil {
		t.Fatal(err)
	}
	got, _ := table.List(ctx, "dst")
	if len(got) != 1 || got[0].ID != "m1" || got[0].ProjectID != "dst" {
		t.Fatalf("dst = %+v", got)
	}
	if src, _ := table.List(ctx, "src"); len(src) != 1 || src[0].ProjectID != "src" {
		t.Fatalf("src = %+v", src)
	}
}

func TestMigrationHistoryTable_ReplaceAllKeepsTheOldHistoryWhenARowFails(t *testing.T) {
	store := testStore(t)
	table := NewMigrationHistoryTable(store)
	ctx := context.Background()
	_, _ = table.Insert(ctx, migrationRow("dst", "old", "keep me"))
	bad := migrationRow("dst", "bad", "x")
	bad.SQL = "nul\x00byte" // JSON escapes it; Postgres refuses \u0000 in jsonb
	if err := table.ReplaceAll(ctx, "dst", []domain.MigrationRecord{migrationRow("dst", "new", "ok"), bad}); err == nil {
		t.Fatal("a row Postgres refuses did not fail the replace")
	}
	if got, _ := table.List(ctx, "dst"); len(got) != 1 || got[0].ID != "old" {
		t.Fatalf("history after a failed replace = %+v, want the old one", got)
	}
}

func TestMigrationHistoryTable_RoundTripsEveryField(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	applied := domain.UTCTime{Time: mustTime(t, "2026-10-07T02:30:00Z")}
	in := domain.MigrationRecord{ID: "m1", ProjectID: "p", Version: "1", Name: "n", Description: "d", SQL: "select 1",
		Status: "APPLIED", AppliedAt: &applied, ExecutionTimeMs: 12, ErrorMessage: "e", Checksum: "abcd1234", Output: "ok"}
	if _, err := table.Insert(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, _ := table.List(ctx, "p")
	if len(got) != 1 || got[0].Name != "n" || got[0].ExecutionTimeMs != 12 || got[0].Checksum != "abcd1234" ||
		got[0].AppliedAt == nil || !got[0].AppliedAt.Time.Equal(applied.Time) {
		t.Fatalf("round trip = %+v", got)
	}
}

func TestMigrationHistoryTable_ReplaceAllLeavesTheCallersRecordsAlone(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	records := []domain.MigrationRecord{migrationRow("src", "m1", "a")}
	if err := table.ReplaceAll(context.Background(), "dst", records); err != nil {
		t.Fatal(err)
	}
	if records[0].ProjectID != "src" {
		t.Fatalf("the caller's record now belongs to %q", records[0].ProjectID)
	}
}
