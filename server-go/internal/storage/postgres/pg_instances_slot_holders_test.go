//go:build integration

package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const slotFailedOrg = "org-failed"

func slotFailedRow(project, org string) *domain.DatabaseInstance {
	row := instanceRow(project, org)
	row.Status = string(domain.StageFailed)
	return row
}

// Owner decision 21 Dec 2026 (EXC-1096): a failed project does not count against the plan, so a Free org
// whose only project failed can create another; a running, paused or still-building one still holds the slot.
func TestFailedProjectDoesNotHoldASlotButLiveOnesDo(t *testing.T) {
	store := testStore(t)
	if err := store.Create(slotFailedRow("proj-fail0001", slotFailedOrg)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := store.CreateWithinOrgLimit(instanceRow("proj-fail0002", slotFailedOrg), 1); err != nil {
		t.Fatalf("a FAILED project must not keep the org out of its slot: %v", err)
	}
	for _, status := range []string{"ACTIVE", "PAUSED", "PAUSING", "RESUMING", domain.StatusProvisioning, string(domain.StatusRestoring)} {
		org := "org-live-" + status
		live := instanceRow("proj-live-"+status, org)
		live.Status = status
		if err := store.Create(live); err != nil {
			t.Fatalf("seed %s: %v", status, err)
		}
		if err := store.CreateWithinOrgLimit(instanceRow("proj-next-"+status, org), 1); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
			t.Fatalf("a %s project must still hold the slot, got %v", status, err)
		}
	}
}

// A FAILED database whose project also runs an app or a site is not a failed project: it keeps its slot.
func TestFailedDatabaseOfAProjectWithAnAppOrSiteStillHoldsASlot(t *testing.T) {
	store := testStore(t)
	if err := store.Create(slotFailedRow("proj-hasapp01", "org-hasapp")); err != nil {
		t.Fatalf("seed: %v", err)
	}
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, version, doc, container_id, created_at)
		VALUES ('proj-hasapp01', 'a1', 'a1', 'RUNNING', 1, '{"tier":"FREE","replicas":1}'::jsonb,
		(SELECT container_id FROM database_instances WHERE project_id = 'proj-hasapp01'), now())`)
	if err := store.CreateWithinOrgLimit(instanceRow("proj-hasapp02", "org-hasapp"), 1); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("a failed database with an app is still a project in use, got %v", err)
	}

	if err := store.Create(slotFailedRow("proj-hassite1", "org-hassite")); err != nil {
		t.Fatalf("seed: %v", err)
	}
	mustExec(t, store, `INSERT INTO sites (id, project_id, name, hostname, created_by, container_id)
		VALUES ('s1', 'proj-hassite1', 'site', 'h.slot.test', 'u-1', (SELECT container_id FROM database_instances WHERE project_id = 'proj-hassite1'))`)
	if err := store.CreateWithinOrgLimit(instanceRow("proj-hassite2", "org-hassite"), 1); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("a failed database with a site is still a project in use, got %v", err)
	}
}

// The list the refusal names and the count the limit uses come from one query, so they agree. Each kind of
// holder is in the fixture, and so is every kind of non-holder.
func TestOrgSlotHoldersMatchTheCount(t *testing.T) {
	store, jobs := slotStore(t) // slotOrg holds slotSource (ACTIVE)
	ctx := context.Background()
	paused := instanceRow("proj-mix-paused", slotOrg)
	paused.Status = "PAUSED"
	pending := instanceRow("proj-mix-pending", slotOrg)
	pending.Status = string(domain.StatusPendingDeletion)
	for _, row := range []*domain.DatabaseInstance{paused, pending, slotFailedRow("proj-mix-failed", slotOrg), instanceRow("proj-mix-theirs", "org-not-mine")} {
		if err := store.Create(row); err != nil {
			t.Fatalf("seed %s: %v", row.ProjectID, err)
		}
	}
	if err := createContainerWithinLimit(store, slotOrg, "empty-one", 0); err != nil {
		t.Fatalf("empty container: %v", err)
	}
	job := copyJob("a", "T1")
	job.NewProjectName = "copy-in-progress"
	if err := jobs.StartRestoreJob(ctx, job, storage.ProjectSlot{OrgID: slotOrg}); err != nil {
		t.Fatalf("start the restore: %v", err)
	}

	holders, err := store.OrgSlotHolders(slotOrg)
	if err != nil {
		t.Fatalf("OrgSlotHolders: %v", err)
	}
	held, err := store.CountOrgProjects(slotOrg)
	if err != nil || held != len(holders) {
		t.Fatalf("count = %d (%v) but the list has %d rows: %v", held, err, len(holders), holders)
	}
	var got []string
	for _, h := range holders {
		got = append(got, h.Name+"|"+h.Status)
	}
	slices.Sort(got)
	want := []string{"copy-in-progress|RESTORING", "empty-one|", slotSource + "|ACTIVE", "proj-mix-paused|PAUSED"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("holders = %v, want %v (no failed, no pending deletion, nothing of another org)", got, want)
	}
}

// A FAILED project holds no slot, so writing it back to PROVISIONING (a retry) takes one: refused while the org
// is full and the row stays FAILED, admitted once a slot is free.
func TestRetryOfAFailedProjectNeedsAFreeSlotInPostgres(t *testing.T) {
	store := testStore(t)
	const org = "org-retry-slot"
	for _, row := range []*domain.DatabaseInstance{slotFailedRow("proj-retry-failed", org), instanceRow("proj-retry-live", org)} {
		if err := store.Create(row); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	retry := slotFailedRow("proj-retry-failed", org)
	retry.Status = domain.StatusProvisioning

	if err := store.UpdateIfStatusWithinOrgLimit(retry, string(domain.StageFailed), 1); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("a retry in a full org must be refused, got %v", err)
	}
	if got, _ := store.FindByProjectID("proj-retry-failed"); got.Status != string(domain.StageFailed) {
		t.Fatalf("a refused retry must leave the project FAILED, got %s", got.Status)
	}
	if err := store.UpdateIfStatusWithinOrgLimit(retry, string(domain.StageFailed), 2); err != nil {
		t.Fatalf("a retry with a free slot must be admitted: %v", err)
	}
}

// A failed database of a project that is in use already has its slot, so retrying it needs no new one, in a
// full org too: the project holds the slot through its other database, its app or its site.
func TestRetryOfAFailedDatabaseOfAProjectInUseTakesNoNewSlot(t *testing.T) {
	store := testStore(t)
	const org = "org-retry-inuse"
	if err := store.Create(slotFailedRow("proj-inuse-failed", org)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, version, doc, container_id, created_at)
		VALUES ('proj-inuse-failed', 'a1', 'a1', 'RUNNING', 1, '{"tier":"FREE","replicas":1}'::jsonb,
		(SELECT container_id FROM database_instances WHERE project_id = 'proj-inuse-failed'), now())`)
	retry := slotFailedRow("proj-inuse-failed", org)
	retry.Status = domain.StatusProvisioning

	if err := store.UpdateIfStatusWithinOrgLimit(retry, string(domain.StageFailed), 1); err != nil {
		t.Fatalf("the project already holds its slot, so a retry takes none: %v", err)
	}
}

// The reopen a k8s retry starts with takes the same slot, with the same refusal, and the same exemption.
func TestAK8sRetryNeedsAFreeSlotInPostgres(t *testing.T) {
	store := testStore(t)
	const org = "org-reopen-slot"
	for _, row := range []*domain.DatabaseInstance{slotFailedRow("proj-reopen-failed", org), instanceRow("proj-reopen-live", org)} {
		if err := store.Create(row); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	if err := retryStart(store, "proj-reopen-failed", domain.Free, 1); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("a reopen in a full org must be refused, got %v", err)
	}
	if got, _ := store.FindByProjectID("proj-reopen-failed"); got.Status != string(domain.StageFailed) || got.NoDatabase {
		t.Fatalf("a refused reopen must leave the project as it was: %+v", got)
	}
	if err := retryStart(store, "proj-reopen-failed", domain.Free, 2); err != nil {
		t.Fatalf("a reopen with a free slot must be admitted: %v", err)
	}
}

// A second database of a project that already has a live one holds no slot of its own: reopening it in a full
// org is admitted (the failing case is the one with no live sibling, above).
func TestReopenOfAFailedSecondDatabaseTakesNoNewSlot(t *testing.T) {
	store := testStore(t)
	const org = "org-reopen-second"
	live := instanceRow("proj-second-live", org)
	if err := store.Create(live); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var container string
	if err := store.db.QueryRow(`SELECT container_id FROM database_instances WHERE project_id = 'proj-second-live'`).Scan(&container); err != nil {
		t.Fatal(err)
	}
	second := slotFailedRow("proj-second-failed", org)
	err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		_, err := w.InsertContainerDatabase(context.Background(), second, container, true)
		return err
	})
	if err != nil {
		t.Fatalf("seed the second database: %v", err)
	}

	if err := retryStart(store, "proj-second-failed", domain.Free, 1); err != nil {
		t.Fatalf("the project already holds its slot through its live database: %v", err)
	}
}

// seedFailedUpgrade makes a project that was live and whose major upgrade failed: its row is FAILED and
// the upgrade run that failed it is on file. That run is what tells it from a create that failed.
func seedFailedUpgrade(t *testing.T, store *Store, project, org string) {
	t.Helper()
	if err := store.Create(slotFailedRow(project, org)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	mustExec(t, store, `INSERT INTO database_major_upgrades (id, project_id, engine, from_version, to_version, status)
		VALUES ($1, $2, 'POSTGRESQL', '16', '17', 'FAILED')`, "run-"+project, project)
}

// A project that was live and then failed (a major upgrade the deployment could not put back) still has the
// customer's data and our resources: it keeps its slot, where a create that failed frees it.
func TestFailedUpgradeKeepsItsSlotWhereAFailedCreateFreesIt(t *testing.T) {
	store := testStore(t)
	seedFailedUpgrade(t, store, "proj-upg-failed", "org-upg")
	if err := store.CreateWithinOrgLimit(instanceRow("proj-upg-next", "org-upg"), 1); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("a project whose upgrade failed must keep its slot, got %v", err)
	}
	holders, err := store.OrgSlotHolders("org-upg")
	if err != nil || len(holders) != 1 || holders[0].Status != string(domain.StageFailed) {
		t.Fatalf("holders = %v (%v), want the upgraded project named", holders, err)
	}
	if err := store.Create(slotFailedRow("proj-create-failed", "org-create")); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWithinOrgLimit(instanceRow("proj-create-next", "org-create"), 1); err != nil {
		t.Fatalf("a failed create must free the slot: %v", err)
	}
}

// The same holds for a database with no live container to count it.
func TestFailedUpgradeOfADatabaseWithNoLiveContainerKeepsItsSlot(t *testing.T) {
	store := testStore(t)
	seedFailedUpgrade(t, store, "proj-upg-orphan", "org-upg-orphan")
	if _, err := store.seed().Exec(`UPDATE projects SET status = 'DELETED', deleted_at = now() WHERE org_id = 'org-upg-orphan'`); err != nil {
		t.Fatal(err)
	}
	if held, err := store.CountOrgProjects("org-upg-orphan"); err != nil || held != 1 {
		t.Fatalf("held = %d (%v), want 1", held, err)
	}
	if err := store.Create(slotFailedRow("proj-never-live", "org-never-live")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`UPDATE projects SET status = 'DELETED', deleted_at = now() WHERE org_id = 'org-never-live'`); err != nil {
		t.Fatal(err)
	}
	if held, err := store.CountOrgProjects("org-never-live"); err != nil || held != 0 {
		t.Fatalf("held = %d (%v), want 0 for a failed create", held, err)
	}
}

// Retrying nothing: a failed upgrade is not a retry candidate, but writing it to another status never needs
// a second slot, since it already holds one.
func TestFailedUpgradeTakesNoNewSlotWhenItMoves(t *testing.T) {
	store := testStore(t)
	seedFailedUpgrade(t, store, "proj-upg-move", "org-upg-move")
	back := slotFailedRow("proj-upg-move", "org-upg-move")
	back.Status = "ACTIVE"
	if err := store.UpdateIfStatusWithinOrgLimit(back, string(domain.StageFailed), 1); err != nil {
		t.Fatalf("the project already holds its slot: %v", err)
	}
}

// The sequence of the live failed-provisioning test, on the real store: a create beside a FAILED project is
// admitted and holds the slot; deleting the FAILED row changes nothing; deleting the running project (its
// container goes with its last database) frees the slot again, so nothing already deleted is counted.
func TestASlotIsHeldByTheProjectBesideAFailedOneUntilThatOneIsDeleted(t *testing.T) {
	store := testStore(t)
	const org = "org-live-seq"
	if err := store.Create(slotFailedRow("proj-seq-failed", org)); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWithinOrgLimit(instanceRow("proj-seq-running", org), 1); err != nil {
		t.Fatalf("a create beside a FAILED project must be admitted: %v", err)
	}
	if err := store.Delete("proj-seq-failed"); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWithinOrgLimit(instanceRow("proj-seq-third", org), 1); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("the running project holds the only slot, got %v", err)
	}
	if err := store.Delete("proj-seq-running"); err != nil {
		t.Fatal(err)
	}
	if held, err := store.CountOrgProjects(org); err != nil || held != 0 {
		t.Fatalf("held = %d (%v) after both were deleted, want 0", held, err)
	}
	if err := store.CreateWithinOrgLimit(instanceRow("proj-seq-third", org), 1); err != nil {
		t.Fatalf("a deleted project must not hold the slot: %v", err)
	}
}

// EXC-1267: a project without a database is stored as ACTIVE with the no_database mark. It holds its slot, and
// is named as holding one without a status, so the customer is not told an empty project is running.
func TestOrgSlotHoldersNameAProjectWithoutADatabaseWithoutAStatus(t *testing.T) {
	store := testStore(t)
	const org = "org-empty-named"
	empty := instanceRow("proj-empty001", org)
	empty.NoDatabase = true
	running := instanceRow("proj-running1", org)
	for _, row := range []*domain.DatabaseInstance{empty, running} {
		if err := store.Create(row); err != nil {
			t.Fatalf("seed %s: %v", row.ProjectID, err)
		}
	}
	want := []string{"proj-empty001|", "proj-running1|ACTIVE"}
	assertHolders(t, store, org, want)

	// The same for rows no live container counts.
	mustExec(t, store, `UPDATE projects SET deleted_at = now() WHERE org_id = 'org-empty-named'`)
	assertHolders(t, store, org, want)
}

func assertHolders(t *testing.T, store *Store, org string, want []string) {
	t.Helper()
	holders, err := store.OrgSlotHolders(org)
	if err != nil {
		t.Fatalf("OrgSlotHolders: %v", err)
	}
	var got []string
	for _, h := range holders {
		got = append(got, h.Name+"|"+h.Status)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("holders = %v, want %v", got, want)
	}
}
