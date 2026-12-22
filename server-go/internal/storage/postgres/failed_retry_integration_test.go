//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-762: the attempt cap is kept in the platform database, so a second
// replica (a second store on the same database) sees the first one's attempts.
func TestRetryAttemptsAreSharedByEveryStoreOnTheDatabase(t *testing.T) {
	ctx := context.Background()
	replicaA := testStore(t)
	replicaB, err := New(replicaA.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { replicaB.Close() })
	now := time.Now().UTC().Truncate(time.Millisecond)

	if err := replicaA.RecordRetryAttempt(ctx, "proj-a", now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := replicaA.RecordRetryAttempt(ctx, "proj-a", now.Add(-5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := replicaA.RecordRetryAttempt(ctx, "proj-b", now); err != nil {
		t.Fatal(err)
	}

	got, err := replicaB.RetryAttemptsSince(ctx, "proj-a", now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].Equal(now.Add(-5*time.Minute)) || !got[1].Equal(now.Add(-10*time.Minute)) {
		t.Fatalf("attempts %v, want the two of proj-a, newest first", got)
	}
}

func TestRetryAttemptsOlderThanTheWindowAreNotCounted(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	now := time.Now().UTC()
	if err := store.RecordRetryAttempt(ctx, "proj-a", now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := store.RetryAttemptsSince(ctx, "proj-a", now.Add(-time.Hour))
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v; want no attempt inside the last hour", got, err)
	}
}

func TestProjectAuditKeepsEntriesInOrderAndPerProject(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	for i, entry := range []storage.ProjectAuditEntry{
		{ProjectID: "proj-a", OrgID: "org-1", ActorUserID: "u-1", Action: "retry_requested", At: at},
		{ProjectID: "proj-b", OrgID: "org-1", ActorUserID: "u-2", Action: "retry_requested", At: at},
		{ProjectID: "proj-a", OrgID: "org-1", ActorUserID: "u-1", Action: "retry_finished", Outcome: "active", DetailKind: "", At: at.Add(time.Minute)},
	} {
		if err := store.AppendProjectAudit(ctx, entry); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	got, err := store.ProjectAudit(ctx, "proj-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Action != "retry_requested" || got[1].Action != "retry_finished" || got[1].Outcome != "active" || got[0].ActorUserID != "u-1" {
		t.Fatalf("audit %+v, want proj-a's two entries in order", got)
	}
}

func failedRow(id string) *domain.DatabaseInstance {
	port := 5432
	return &domain.DatabaseInstance{
		ProjectID: id, ProjectName: id, OrgID: "org-1", OwnerID: "u-1", DBType: domain.PostgreSQL, Tier: domain.Free,
		Namespace: "org-1-" + id, PostgresVersion: "17", Status: "FAILED", CurrentStage: domain.StageFailed,
		Host: "h", Port: &port, DatabaseName: "app", Username: "u",
		FailureReason: "boom", RollbackLog: `[{"name":"delete namespace org-1-` + id + `","ok":true,"forFailure":"boom"}]`,
	}
}

func TestReopenFailedForDatabaseAndBack(t *testing.T) {
	store := testStore(t)
	if err := store.Create(failedRow("p-1")); err != nil {
		t.Fatal(err)
	}
	if err := store.ReopenFailedForDatabase("p-1", domain.Standard, 0); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, _ := store.FindByProjectID("p-1")
	if got.Status != "ACTIVE" || !got.NoDatabase || got.Tier != domain.Standard || got.Host != "" || got.Port != nil || got.FailureReason != "boom" || got.RollbackLog == "" {
		t.Fatalf("reopened %+v", got)
	}
	if err := store.ReopenFailedForDatabase("p-1", domain.Free, 0); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("reopen twice: %v, want ErrProjectStatusChanged", err)
	}
	if err := store.ReturnReopenedToFailed("p-1"); err != nil {
		t.Fatalf("return: %v", err)
	}
	got, _ = store.FindByProjectID("p-1")
	if got.Status != "FAILED" || got.CurrentStage != domain.StageFailed || got.NoDatabase || got.FailureReason != "boom" {
		t.Fatalf("returned %+v", got)
	}
}

func TestReopenFailedForDatabaseRefusesALiveProjectAndAMissingOne(t *testing.T) {
	store := testStore(t)
	live := failedRow("p-live")
	live.Status, live.CurrentStage = "ACTIVE", domain.StageCompleted
	if err := store.Create(live); err != nil {
		t.Fatal(err)
	}
	if err := store.ReopenFailedForDatabase("p-live", domain.Free, 0); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("live: %v", err)
	}
	if err := store.ReturnReopenedToFailed("p-live"); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("a live project with a database goes nowhere: %v", err)
	}
	if err := store.ReopenFailedForDatabase("nope", domain.Free, 0); !errors.Is(err, storage.ErrProjectNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

// A reopened project is admitted again as a new database: the reservation the
// failed one held is cleared, so the plan budget cannot be skipped by a retry.
func TestReopenFailedForDatabaseClearsTheReservation(t *testing.T) {
	store := testStore(t)
	if err := store.Create(failedRow("p-res")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE database_instances SET reserved_copies = 1 WHERE project_id = 'p-res'`); err != nil {
		t.Fatal(err)
	}
	if err := store.ReopenFailedForDatabase("p-res", domain.Free, 0); err != nil {
		t.Fatal(err)
	}
	var copies int
	if err := store.db.QueryRow(`SELECT reserved_copies FROM database_instances WHERE project_id = 'p-res'`).Scan(&copies); err != nil || copies != 0 {
		t.Fatalf("reserved copies %d, %v; want 0", copies, err)
	}
}

func TestReturnReopenedRefusesAProjectWithNoFailureOnRecord(t *testing.T) {
	store := testStore(t)
	bare := failedRow("p-bare")
	bare.Status, bare.CurrentStage, bare.NoDatabase, bare.FailureReason = "ACTIVE", domain.StageCompleted, true, ""
	if err := store.Create(bare); err != nil {
		t.Fatal(err)
	}
	if err := store.ReturnReopenedToFailed("p-bare"); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("a project with no failure on record: %v, want ErrProjectStatusChanged", err)
	}
}

func TestDeletingAProjectDropsItsRetryAttempts(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.Create(failedRow("p-gone")); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if err := store.RecordRetryAttempt(ctx, "p-gone", at); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("p-gone"); err != nil {
		t.Fatal(err)
	}
	left, err := store.RetryAttemptsSince(ctx, "p-gone", at.Add(-time.Hour))
	if err != nil || len(left) != 0 {
		t.Fatalf("attempts after delete: %v, err %v, want none", left, err)
	}
}
