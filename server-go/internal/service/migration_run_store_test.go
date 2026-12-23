package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func runningRecord(project, id string, beat time.Time) domain.MigrationRecord {
	return domain.MigrationRecord{
		ID: id, ProjectID: project, SQL: "select 1", Status: migrationStatusRunning,
		StartedAt: &domain.UTCTime{Time: beat}, HeartbeatAt: &domain.UTCTime{Time: beat},
	}
}

func TestMemoryStore_SettleOnlyReplacesARunningRecord(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryMigrationHistoryStore()
	beat := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	_, _ = store.Insert(ctx, runningRecord("p", "m1", beat))

	done := runningRecord("p", "m1", beat)
	done.Status = migrationStatusApplied
	if ok, err := store.Settle(ctx, done); err != nil || !ok {
		t.Fatalf("settling a running record: ok=%v err=%v", ok, err)
	}
	other := done
	other.Status = migrationStatusFailed
	if ok, err := store.Settle(ctx, other); err != nil || ok {
		t.Fatalf("a settled record was replaced again: ok=%v err=%v", ok, err)
	}
	got, _ := store.Get(ctx, "p", "m1")
	if got == nil || got.Status != migrationStatusApplied {
		t.Fatalf("got %+v, want the first settlement to stay", got)
	}
	if ok, _ := store.Settle(ctx, runningRecord("p", "missing", beat)); ok {
		t.Fatal("a record that is not in the table was written")
	}
}

func TestMemoryStore_HeartbeatMovesOnlyARunningRecord(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryMigrationHistoryStore()
	beat := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	_, _ = store.Insert(ctx, runningRecord("p", "m1", beat))
	later := beat.Add(30 * time.Second)
	if ok, err := store.Heartbeat(ctx, "p", "m1", later); err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	got, _ := store.Get(ctx, "p", "m1")
	if !got.HeartbeatAt.Time.Equal(later) {
		t.Fatalf("heartbeat %v, want %v", got.HeartbeatAt, later)
	}
	done := *got
	done.Status = migrationStatusFailed
	_, _ = store.Settle(ctx, done)
	if ok, _ := store.Heartbeat(ctx, "p", "m1", later.Add(time.Minute)); ok {
		t.Fatal("a settled record kept a heartbeat")
	}
}

func TestMemoryStore_ListRunningAcrossProjects(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryMigrationHistoryStore()
	beat := time.Now()
	_, _ = store.Insert(ctx, runningRecord("a", "m1", beat))
	_, _ = store.Insert(ctx, runningRecord("b", "m1", beat))
	done := runningRecord("b", "m2", beat)
	done.Status = migrationStatusApplied
	_, _ = store.Insert(ctx, done)
	got, err := store.ListRunning(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d running (err %v), want the two RUNNING ones", len(got), err)
	}
}

// A restored copy must not inherit a run that belongs to the source: the reaper would settle it for a database
// that never ran it.
func TestCopyMigrationHistory_LeavesARunningRecordBehind(t *testing.T) {
	history, table, _ := newHistory(t)
	ctx := context.Background()
	_, _ = table.Insert(ctx, domain.MigrationRecord{ID: "m1", ProjectID: "src", SQL: "select 1", Status: migrationStatusApplied})
	_, _ = table.Insert(ctx, runningRecord("src", "m2", time.Now()))
	if err := history.CopyMigrationHistory(ctx, "src", "dst"); err != nil {
		t.Fatal(err)
	}
	got, _ := history.List(ctx, "dst")
	if len(got) != 1 || got[0].ID != "m1" {
		t.Fatalf("copy holds %+v, want only the applied record", got)
	}
}

func TestPublicView_HidesWhatOnlyTheServiceNeeds(t *testing.T) {
	beat := time.Now()
	rec := runningRecord("p", "m1", beat)
	rec.Replica, rec.Atomic = "provisioning-7d9f", true
	view := rec.Public()
	if view.Replica != "" || view.HeartbeatAt != nil || view.Atomic {
		t.Fatalf("internal fields leaked: %+v", view)
	}
	if view.StartedAt == nil || view.Status != migrationStatusRunning || view.ID != "m1" {
		t.Fatalf("public fields lost: %+v", view)
	}
	if rec.Replica == "" || rec.HeartbeatAt == nil {
		t.Fatal("Public changed the record it was called on")
	}
}
