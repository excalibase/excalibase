//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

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

func runningRow(project, id string) domain.MigrationRecord {
	beat := &domain.UTCTime{Time: time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)}
	return domain.MigrationRecord{ProjectID: project, ID: id, SQL: "select 1", Status: "RUNNING", StartedAt: beat, HeartbeatAt: beat, Replica: "pod-a", Atomic: true}
}

func TestMigrationHistoryTable_SettleReplacesOnlyARunningRecordOnce(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	if _, err := table.Insert(ctx, runningRow("p", "m1")); err != nil {
		t.Fatal(err)
	}
	done := runningRow("p", "m1")
	done.Status, done.Output = "APPLIED", "ok"
	if ok, err := table.Settle(ctx, done); err != nil || !ok {
		t.Fatalf("settle = %v, %v", ok, err)
	}
	late := done
	late.Status = "FAILED"
	if ok, err := table.Settle(ctx, late); err != nil || ok {
		t.Fatalf("a second settlement = %v, %v; want false", ok, err)
	}
	got, err := table.Get(ctx, "p", "m1")
	if err != nil || got == nil || got.Status != "APPLIED" || got.Output != "ok" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if ok, _ := table.Settle(ctx, runningRow("p", "absent")); ok {
		t.Fatal("settled a row that is not there")
	}
	if none, err := table.Get(ctx, "p", "absent"); err != nil || none != nil {
		t.Fatalf("get of an absent id = %+v, %v", none, err)
	}
}

func TestMigrationHistoryTable_HeartbeatMovesOnlyARunningRecordAndKeepsTheRest(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	_, _ = table.Insert(ctx, runningRow("p", "m1"))
	later := time.Date(2026, 12, 23, 1, 5, 0, 0, time.UTC)
	if ok, err := table.Heartbeat(ctx, "p", "m1", later); err != nil || !ok {
		t.Fatalf("heartbeat = %v, %v", ok, err)
	}
	got, _ := table.Get(ctx, "p", "m1")
	if !got.HeartbeatAt.Time.Equal(later) || got.Replica != "pod-a" || got.SQL != "select 1" {
		t.Fatalf("got %+v", got)
	}
	done := *got
	done.Status = "FAILED"
	_, _ = table.Settle(ctx, done)
	if ok, _ := table.Heartbeat(ctx, "p", "m1", later.Add(time.Hour)); ok {
		t.Fatal("a settled record took a heartbeat")
	}
}

func TestMigrationHistoryTable_ListRunningIsEveryProjectsRunningRecordsOnly(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	for _, r := range []domain.MigrationRecord{runningRow("a", "m1"), runningRow("b", "m1"), migrationRow("b", "m2", "x")} {
		_, _ = table.Insert(ctx, r)
	}
	got, err := table.ListRunning(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d running, %v", len(got), err)
	}
}

func TestMigrationHistoryTable_ResolveReplacesOnlyARecordWhoseOutcomeIsUnknownOnce(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	record := domain.MigrationRecord{ProjectID: "p", ID: "mig-1", Version: "V1", Status: "FAILED", OutcomeUnknown: true, TransactionID: "742"}
	if _, err := table.Insert(ctx, record); err != nil {
		t.Fatal(err)
	}
	settled := record
	settled.Status, settled.OutcomeUnknown = "APPLIED", false

	first, err := table.Resolve(ctx, settled)
	if err != nil || !first {
		t.Fatalf("resolve = %v, %v", first, err)
	}
	late := settled
	late.Status = "FAILED"
	if again, err := table.Resolve(ctx, late); err != nil || again {
		t.Fatalf("a second resolve = %v, %v", again, err)
	}
	if got, _ := table.Get(ctx, "p", "mig-1"); got == nil || got.Status != "APPLIED" || got.TransactionID != "742" {
		t.Errorf("record = %+v", got)
	}
}

func TestMigrationHistoryTable_SaveTransactionMarksOnlyARunningRecordAndKeepsTheRest(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	_, _ = table.Insert(ctx, runningRow("p", "m1"))
	_, _ = table.Insert(ctx, migrationRow("p", "m2", "x"))

	saved, err := table.SaveTransaction(ctx, "p", "m1", "742", "cluster/00000001/5")
	if err != nil || !saved {
		t.Fatalf("saved=%v err=%v", saved, err)
	}
	got, err := table.Get(ctx, "p", "m1")
	if err != nil || got.TransactionID != "742" || got.TransactionDatabase != "cluster/00000001/5" {
		t.Fatalf("got %+v err=%v", got, err)
	}
	want := runningRow("p", "m1")
	if got.Status != want.Status || got.Version != want.Version || got.Replica != want.Replica {
		t.Errorf("the rest changed: %+v", got)
	}
	for _, id := range []string{"m2", "missing"} {
		if saved, err := table.SaveTransaction(ctx, "p", id, "743", "d"); err != nil || saved {
			t.Errorf("%s: saved=%v err=%v", id, saved, err)
		}
	}
}

func TestMigrationHistoryTable_SettleReadWritesOnlyOverTheTransactionItRead(t *testing.T) {
	table := NewMigrationHistoryTable(testStore(t))
	ctx := context.Background()
	_, _ = table.Insert(ctx, runningRow("p", "m1"))
	_, _ = table.Insert(ctx, runningRow("p", "m2"))
	if _, err := table.SaveTransaction(ctx, "p", "m1", "742", "d"); err != nil {
		t.Fatal(err)
	}
	final := func(id string) domain.MigrationRecord {
		record := runningRow("p", id)
		record.Status = "FAILED"
		return record
	}
	for _, tc := range []struct {
		id, read string
		want     bool
	}{{"m1", "", false}, {"m1", "741", false}, {"m2", "742", false}, {"m2", "", true}, {"m1", "742", true}, {"m1", "742", false}} {
		if settled, err := table.SettleRead(ctx, final(tc.id), tc.read); err != nil || settled != tc.want {
			t.Errorf("%s read %q: settled=%v err=%v", tc.id, tc.read, settled, err)
		}
	}
}
