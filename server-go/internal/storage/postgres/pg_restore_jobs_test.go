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

func TestRestoreJobs_RoundTrip(t *testing.T) {
	store := testStore(t)
	rs := NewRestoreJobs(store)
	ctx := context.Background()

	if err := rs.UpsertRestoreJob(ctx, &domain.RestoreJob{
		ID: "j1", SourceProjectID: "src", NewProjectID: "dst",
		Status: domain.RestoreStatusRunning, CurrentStep: "fetch", TargetKind: "time", TargetValue: "2026-05-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	got, err := rs.FindRestoreJob(ctx, "src", "j1")
	if err != nil || got == nil {
		t.Fatalf("Find: %v", err)
	}
	if got.SourceProjectID != "src" || got.CurrentStep != "fetch" || got.TargetValue != "2026-05-01T00:00:00Z" {
		t.Errorf("roundtrip: %+v", got)
	}
}

func TestRestoreJobs_ListRunning(t *testing.T) {
	store := testStore(t)
	rs := NewRestoreJobs(store)
	ctx := context.Background()

	rs.UpsertRestoreJob(ctx, &domain.RestoreJob{ID: "r1", SourceProjectID: "s", NewProjectID: "d", Status: domain.RestoreStatusRunning, TargetKind: "latest"})
	rs.UpsertRestoreJob(ctx, &domain.RestoreJob{ID: "r2", SourceProjectID: "s", NewProjectID: "d2", Status: domain.RestoreStatusCompleted, TargetKind: "latest"})

	got, _ := rs.ListRunningRestoreJobs(ctx)
	if len(got) != 1 || got[0].ID != "r1" {
		t.Errorf("running: %+v", got)
	}
}

// The restore target id is generated (EXC-415), so the job row is the only
// place the new project's admin can learn it. Project-scoped lookup (EXC-399)
// must still resolve for BOTH named projects and for nobody else.
func TestRestoreJobs_GeneratedTargetIDStaysProjectScoped(t *testing.T) {
	store := testStore(t)
	rs := NewRestoreJobs(store)
	ctx := context.Background()

	const generatedTarget = "proj-gen4t9xq2p"
	if err := rs.UpsertRestoreJob(ctx, &domain.RestoreJob{
		ID: "j-scoped", SourceProjectID: "proj-source01", NewProjectID: generatedTarget,
		NewProjectName: "restored orders",
		Status:         domain.RestoreStatusRunning, TargetKind: "latest",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	for _, caller := range []string{"proj-source01", generatedTarget} {
		got, err := rs.FindRestoreJob(ctx, caller, "j-scoped")
		if err != nil || got == nil {
			t.Fatalf("caller %q must see the job: %v", caller, err)
		}
		if got.NewProjectID != generatedTarget || got.NewProjectName != "restored orders" {
			t.Errorf("caller %q got: %+v", caller, got)
		}
	}

	got, err := rs.FindRestoreJob(ctx, "proj-stranger1", "j-scoped")
	if err != nil {
		t.Fatalf("Find as a third project: %v", err)
	}
	if got != nil {
		t.Errorf("a project named nowhere on the job must not reach it: %+v", got)
	}
}

// The conditional UPDATE is what makes multi-replica restores safe, so it is
// tested against the real table rather than only a fake.
func TestRestoreJobs_OnlyTheOwnerMayWriteARunningJob(t *testing.T) {
	store := testStore(t)
	rs := NewRestoreJobs(store)
	ctx := context.Background()

	if err := rs.UpsertRestoreJob(ctx, &domain.RestoreJob{
		ID: "own1", SourceProjectID: "src", NewProjectID: "dst",
		Status: domain.RestoreStatusRunning, Owner: "replica-a",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	mine := domain.RestoreJob{ID: "own1", Status: domain.RestoreStatusRunning, CurrentStep: "recovering"}
	ok, err := rs.UpdateRunningRestoreJob(ctx, &mine, "replica-a")
	if err != nil || !ok {
		t.Fatalf("the owner's write must land: ok=%v err=%v", ok, err)
	}

	theirs := domain.RestoreJob{ID: "own1", Status: domain.RestoreStatusCompleted}
	ok, err = rs.UpdateRunningRestoreJob(ctx, &theirs, "replica-b")
	if err != nil {
		t.Fatalf("UpdateRunningRestoreJob: %v", err)
	}
	if ok {
		t.Error("a replica that does not own the job must not write it")
	}
	got, _ := rs.FindRestoreJob(ctx, "src", "own1")
	if got.Status != domain.RestoreStatusRunning || got.CurrentStep != "recovering" {
		t.Errorf("job was written by a non-owner: %+v", got)
	}
}

func TestRestoreJobs_TerminalJobsAreNotWritable(t *testing.T) {
	store := testStore(t)
	rs := NewRestoreJobs(store)
	ctx := context.Background()
	if err := rs.UpsertRestoreJob(ctx, &domain.RestoreJob{
		ID: "term1", SourceProjectID: "src", NewProjectID: "dst",
		Status: domain.RestoreStatusFailed, Owner: "replica-a",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	back := domain.RestoreJob{ID: "term1", Status: domain.RestoreStatusCompleted}
	ok, err := rs.UpdateRunningRestoreJob(ctx, &back, "replica-a")
	if err != nil {
		t.Fatalf("UpdateRunningRestoreJob: %v", err)
	}
	if ok {
		t.Error("a FAILED job must not be writable back to COMPLETED")
	}
	if held, err := rs.HeartbeatRestoreJob(ctx, "term1", "replica-a"); err != nil || held {
		t.Errorf("a terminal job cannot be held: held=%v err=%v", held, err)
	}
}

func TestRestoreJobs_SweepSparesLiveOwnersAndFailsSilentOnes(t *testing.T) {
	store := testStore(t)
	rs := NewRestoreJobs(store)
	ctx := context.Background()
	for _, id := range []string{"live", "silent"} {
		if err := rs.UpsertRestoreJob(ctx, &domain.RestoreJob{
			ID: id, SourceProjectID: "src", NewProjectID: "dst-" + id,
			Status: domain.RestoreStatusRunning, Owner: "replica-a",
		}); err != nil {
			t.Fatalf("Upsert %s: %v", id, err)
		}
	}
	// "live" has just beaten; both were written moments ago, so a sweep with
	// a generous staleness bound must spare them.
	if held, err := rs.HeartbeatRestoreJob(ctx, "live", "replica-a"); err != nil || !held {
		t.Fatalf("heartbeat: held=%v err=%v", held, err)
	}
	failed, err := rs.FailAbandonedRestoreJobs(ctx, "replica-b", time.Hour, "abandoned")
	if err != nil {
		t.Fatalf("FailAbandonedRestoreJobs: %v", err)
	}
	if len(failed) != 0 {
		t.Errorf("fresh heartbeats must be spared, failed=%v", failed)
	}

	// With a zero staleness bound every heartbeat is already stale — except
	// for the sweeper's own jobs, which it knows are alive.
	failed, err = rs.FailAbandonedRestoreJobs(ctx, "replica-a", 0, "abandoned")
	if err != nil {
		t.Fatalf("FailAbandonedRestoreJobs: %v", err)
	}
	if len(failed) != 0 {
		t.Errorf("a replica must never fail its own jobs, failed=%v", failed)
	}
	failed, err = rs.FailAbandonedRestoreJobs(ctx, "replica-b", 0, "abandoned")
	if err != nil {
		t.Fatalf("FailAbandonedRestoreJobs: %v", err)
	}
	if len(failed) != 2 {
		t.Errorf("both silent jobs must be failed, failed=%v", failed)
	}
	got, _ := rs.FindRestoreJob(ctx, "src", "silent")
	if got.Status != domain.RestoreStatusFailed || got.FailureReason != "abandoned" {
		t.Errorf("swept job: %+v", got)
	}
}

func seedAbandonedCandidates(t *testing.T, rs *RestoreJobsStore) {
	t.Helper()
	for _, id := range []string{"quiet", "alive"} {
		if err := rs.UpsertRestoreJob(context.Background(), &domain.RestoreJob{ID: id, SourceProjectID: "src", NewProjectID: "dst-" + id,
			Status: domain.RestoreStatusRunning, Mode: domain.RestoreModeNewProject, TargetKind: "latest", Owner: "replica-a"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestoreJobs_FindAbandonedListsOnlyWhatIsStaleAndNotOwn(t *testing.T) {
	rs := NewRestoreJobs(testStore(t))
	ctx := context.Background()
	seedAbandonedCandidates(t, rs)
	if found, err := rs.FindAbandonedRestoreJobs(ctx, "replica-b", time.Hour); err != nil || len(found) != 0 {
		t.Fatalf("fresh heartbeats listed: %v %v", found, err)
	}
	if found, _ := rs.FindAbandonedRestoreJobs(ctx, "replica-a", 0); len(found) != 0 {
		t.Fatalf("own jobs listed: %v", found)
	}
	found, err := rs.FindAbandonedRestoreJobs(ctx, "replica-b", 0)
	if err != nil || len(found) != 2 || found[0].Mode != domain.RestoreModeNewProject || found[0].NewProjectID == "" {
		t.Fatalf("listed %v %v", found, err)
	}
	if got, _ := rs.FindRestoreJob(ctx, "src", "quiet"); got.Status != domain.RestoreStatusRunning {
		t.Fatalf("listing failed a job: %s", got.Status)
	}
}

// stampOf is the heartbeat stamp a look reads for one job.
func stampOf(t *testing.T, rs *RestoreJobsStore, id string) string {
	t.Helper()
	found, err := rs.FindAbandonedRestoreJobs(context.Background(), "replica-b", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range found {
		if j.ID == id {
			return j.HeartbeatAt
		}
	}
	t.Fatalf("job %s not listed", id)
	return ""
}

func TestRestoreJobs_AnOwnerThatBeatBetweenTheLookAndTheFenceKeepsItsJob(t *testing.T) {
	rs := NewRestoreJobs(testStore(t))
	ctx := context.Background()
	seedAbandonedCandidates(t, rs)
	seen := stampOf(t, rs, "quiet")
	time.Sleep(5 * time.Millisecond)
	if held, err := rs.HeartbeatRestoreJob(ctx, "quiet", "replica-a"); err != nil || !held {
		t.Fatalf("beat: %v %v", held, err)
	}
	if ok, err := rs.FenceRestoreJob(ctx, "quiet", "replica-a", seen, "settling-b"); err != nil || ok {
		t.Fatalf("a job whose owner beat again was fenced: %v %v", ok, err)
	}
}

func TestRestoreJobs_FenceLandsOnTheStampSeenAndStopsTheOldOwner(t *testing.T) {
	rs := NewRestoreJobs(testStore(t))
	ctx := context.Background()
	seedAbandonedCandidates(t, rs)
	stamp := stampOf(t, rs, "quiet")
	if ok, _ := rs.FenceRestoreJob(ctx, "quiet", "someone-else", stamp, "settling-b"); ok {
		t.Fatal("fenced from an owner it was not seen with")
	}
	if ok, err := rs.FenceRestoreJob(ctx, "quiet", "replica-a", stamp, "settling-b"); err != nil || !ok {
		t.Fatalf("fence: %v %v", ok, err)
	}
	if ok, _ := rs.FenceRestoreJob(ctx, "quiet", "replica-a", stamp, "settling-c"); ok {
		t.Fatal("a fenced job was fenced again from its old owner")
	}
	if held, _ := rs.HeartbeatRestoreJob(ctx, "quiet", "replica-a"); held {
		t.Fatal("the old owner can still beat")
	}
	if ok, _ := rs.UpdateRunningRestoreJob(ctx, &domain.RestoreJob{ID: "quiet", Status: domain.RestoreStatusCompleted}, "replica-a"); ok {
		t.Fatal("the old owner can still write")
	}
	if got, _ := rs.FindRestoreJob(ctx, "src", "quiet"); got.Status != domain.RestoreStatusRunning || got.Owner != "settling-b" {
		t.Fatalf("job %+v", got)
	}
}

func TestRestoreJobs_SettleFencedEndsOnlyAJobTheCallerFenced(t *testing.T) {
	rs := NewRestoreJobs(testStore(t))
	ctx := context.Background()
	seedAbandonedCandidates(t, rs)
	found, _ := rs.FindAbandonedRestoreJobs(ctx, "replica-b", 0)
	for _, j := range found {
		if j.ID == "quiet" {
			if ok, err := rs.FenceRestoreJob(ctx, "quiet", "replica-a", j.HeartbeatAt, "settling-b"); err != nil || !ok {
				t.Fatalf("fence: %v %v", ok, err)
			}
		}
	}
	if ok, _ := rs.SettleFencedRestoreJob(ctx, "quiet", "settling-c", domain.RestoreStatusFailed, "x"); ok {
		t.Fatal("ended by a pod that did not fence it")
	}
	if ok, _ := rs.SettleFencedRestoreJob(ctx, "alive", "settling-b", domain.RestoreStatusFailed, "x"); ok {
		t.Fatal("ended a job nobody fenced")
	}
	if ok, err := rs.SettleFencedRestoreJob(ctx, "quiet", "settling-b", domain.RestoreStatusFailed, "settled"); err != nil || !ok {
		t.Fatalf("settle: %v %v", ok, err)
	}
	if ok, _ := rs.SettleFencedRestoreJob(ctx, "quiet", "settling-b", domain.RestoreStatusCompleted, "again"); ok {
		t.Fatal("a job was ended twice")
	}
	got, _ := rs.FindRestoreJob(ctx, "src", "quiet")
	if got.Status != domain.RestoreStatusFailed || got.FailureReason != "settled" {
		t.Fatalf("job %+v", got)
	}
}

func TestInstances_BeginDeletionIfStatusClaimsOnlyUnderTheStatusAndNeverTouchesAnActiveRow(t *testing.T) {
	store := testStore(t)
	active := instanceRow("proj-gate0001", "org-gate")
	active.Status = "ACTIVE"
	restoring := instanceRow("proj-gate0002", "org-gate")
	restoring.Status = "RESTORING"
	for _, row := range []*domain.DatabaseInstance{active, restoring} {
		if err := store.Create(row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.BeginDeletionIfStatus(active.ProjectID, nil, "RESTORING", "FAILED"); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("an ACTIVE project was claimed: %v", err)
	}
	if got, _ := store.FindByProjectID(active.ProjectID); got.Status != "ACTIVE" {
		t.Fatalf("a refused claim wrote the row: %s", got.Status)
	}
	if _, err := store.BeginDeletionIfStatus(restoring.ProjectID, nil, "RESTORING", "FAILED"); err != nil {
		t.Fatalf("a RESTORING project was refused: %v", err)
	}
	if got, _ := store.FindByProjectID(restoring.ProjectID); got.Status != "DELETING" {
		t.Fatalf("status %s", got.Status)
	}
	// The owner's activation, conditional on RESTORING, now loses to the claim.
	late := restoring.Clone()
	late.Status = "ACTIVE"
	if err := store.UpdateIfStatus(late, "RESTORING"); err == nil {
		t.Fatal("the owner made a claimed project ACTIVE")
	}
	if _, err := store.BeginDeletionIfStatus("missing", nil, "RESTORING"); !errors.Is(err, storage.ErrProjectNotFound) {
		t.Fatalf("a missing project: %v", err)
	}
}

func TestRestoreJobs_ListInPlaceIsOneProjectsInPlaceRestoresOldestFirst(t *testing.T) {
	rs := NewRestoreJobs(testStore(t))
	ctx := context.Background()
	for _, j := range []domain.RestoreJob{
		{ID: "first", SourceProjectID: "src", NewProjectID: "src", Mode: domain.RestoreModeInPlace, Status: domain.RestoreStatusFailed},
		{ID: "copy", SourceProjectID: "src", NewProjectID: "new", Mode: domain.RestoreModeNewProject, Status: domain.RestoreStatusCompleted},
		{ID: "other", SourceProjectID: "b", NewProjectID: "b", Mode: domain.RestoreModeInPlace, Status: domain.RestoreStatusCompleted},
		{ID: "second", SourceProjectID: "src", NewProjectID: "src", Mode: domain.RestoreModeInPlace, Status: domain.RestoreStatusCompleted},
	} {
		if err := rs.UpsertRestoreJob(ctx, &j); err != nil {
			t.Fatal(err)
		}
	}
	got, err := rs.ListInPlaceRestoreJobs(ctx, "src")
	if err != nil || len(got) != 2 || got[0].ID != "first" || got[1].ID != "second" {
		t.Fatalf("got %+v, %v", got, err)
	}
}
