//go:build integration

package apppreviews_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitebuildstest"
)

func candidate(project, app string, number int) *apppreviews.Preview {
	now := time.Now().UTC()
	return &apppreviews.Preview{ID: fmt.Sprintf("pv-%s-%d", app, number), AppID: app, ProjectID: project, Number: number,
		Hostname: fmt.Sprintf("web--%s-%d.apps.test", app, number), Status: apppreviews.StatusBuilding, CommitSHA: "sha", CreatedAt: now, UpdatedAt: now}
}

func TestStore_ProjectCapHoldsUnderConcurrentOpens(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	var wg sync.WaitGroup
	var mu sync.Mutex
	opened, refused := 0, 0
	for number := 1; number <= 8; number++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.Open(ctx, candidate(h.Project, app, number), 3, 50)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				opened++
			} else if errors.Is(err, apppreviews.ErrLimitReached) {
				refused++
			} else {
				t.Errorf("open %d: %v", number, err)
			}
		}()
	}
	wg.Wait()
	if opened != 3 || refused != 5 {
		t.Fatalf("opened %d refused %d, want 3 and 5", opened, refused)
	}
}

func TestStore_ReopenInstallCapAndRemoval(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	// The install cap counts every project's previews, so start from none.
	if _, err := h.SQL().Exec(`DELETE FROM app_previews`); err != nil {
		t.Fatal(err)
	}
	first, err := store.Open(ctx, candidate(h.Project, app, 1), 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	again := candidate(h.Project, app, 1)
	again.ID, again.Hostname, again.CommitSHA = "pv-other", "web--other.apps.test", "sha2"
	reopened, err := store.Open(ctx, again, 1, 1)
	if err != nil || reopened.ID != first.ID || reopened.CommitSHA != "sha2" || reopened.Hostname != first.Hostname {
		t.Fatalf("a push to the same pull request must keep the preview and its link: %+v %v", reopened, err)
	}
	if _, err := store.Open(ctx, candidate(h.Project, app, 2), 2, 1); !errors.Is(err, apppreviews.ErrInstallFull) {
		t.Errorf("install cap: %v", err)
	}
	if err := store.MarkRemoving(ctx, h.Project, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(ctx, candidate(h.Project, app, 1), 5, 5); !errors.Is(err, apppreviews.ErrRemoving) {
		t.Errorf("a preview being removed: %v", err)
	}
	if used, _ := store.Count(ctx, h.Project); used != 1 {
		t.Errorf("a REMOVING preview still counts: %d", used)
	}
	if err := store.Delete(ctx, h.Project, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, h.Project, first.ID); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
	other, err := store.Get(ctx, "proj-other", app, first.ID)
	if err != nil || other != nil {
		t.Errorf("another project reads it: %+v %v", other, err)
	}
	if _, err := store.Open(ctx, candidate("proj-other", app, 9), 5, 5); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Errorf("an app of another project: %v", err)
	}
}

func TestStore_DeletingTheAppTakesItsPreviewsRows(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	if _, err := store.Open(ctx, candidate(h.Project, app, 1), 3, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := h.SQL().Exec(`DELETE FROM apps WHERE project_id = $1 AND id = $2`, h.Project, app); err != nil {
		t.Fatal(err)
	}
	if used, _ := store.Count(ctx, h.Project); used != 0 {
		t.Errorf("rows stay after the app: %d", used)
	}
}

func TestStore_FailNeverTakesAPreviewOutOfRemoving(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened, err := store.Open(ctx, candidate(h.Project, app, 40), 3, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRemoving(ctx, h.Project, opened.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Fail(ctx, h.Project, opened.ID, "late failure"); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Fatalf("Fail on a removing preview: %v", err)
	}
	held, err := store.Get(ctx, h.Project, app, opened.ID)
	if err != nil || held.Status != apppreviews.StatusRemoving {
		t.Fatalf("held = %+v, %v", held, err)
	}
}

// A removal waits for an open in flight, so a pull request's reopening and removal never interleave.
func TestStore_RemovalWaitsForTheLockAnOpenHolds(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened, err := store.Open(ctx, candidate(h.Project, app, 50), 3, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := h.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(6601)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- store.MarkRemoving(ctx, h.Project, opened.ID) }()
	select {
	case err := <-done:
		t.Fatalf("the removal went ahead of an open holding the lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the removal after the lock was released: %v", err)
	}
}

// A row read before a removal landed must not be reopened over it, whatever status the stale read held.
func TestStore_ReopenRefusesARowThatBecameRemovingAfterItWasRead(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened, err := store.Open(ctx, candidate(h.Project, app, 60), 3, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	stale := *opened // read while BUILDING
	if err := store.MarkRemoving(ctx, h.Project, opened.ID); err != nil {
		t.Fatal(err)
	}
	tx, err := h.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := apppreviews.ReopenForTest(ctx, tx, &stale, candidate(h.Project, app, 60)); !errors.Is(err, apppreviews.ErrRemoving) {
		t.Fatalf("reopen over a removal: %v", err)
	}
}

// A parent that began its delete takes no new preview, whatever Open read a moment before.
func TestStore_ADeletingParentTakesNoNewPreview(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	if _, err := h.SQL().Exec(`UPDATE apps SET status = 'DELETING' WHERE project_id = $1 AND id = $2`, h.Project, app); err != nil {
		t.Fatal(err)
	}
	if _, err := apppreviews.NewPostgresStore(h.SQL()).Open(context.Background(), candidate(h.Project, app, 70), 3, 100_000); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Fatalf("a preview opened on a deleting app: %v", err)
	}
}

// An open waiting on a delete in flight must take the delete's status, not the one it read before: the row
// lock on the parent is what makes the delete's status change and the new preview row happen in one order.
func TestStore_AnOpenThatWaitsOnADeleteTakesNoPreview(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	ctx := context.Background()
	tx, err := h.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM apps WHERE project_id = $1 AND id = $2 FOR UPDATE`, h.Project, app); err != nil {
		t.Fatal(err)
	}
	opened := make(chan error, 1)
	go func() {
		_, openErr := apppreviews.NewPostgresStore(h.SQL()).Open(ctx, candidate(h.Project, app, 80), 3, 100_000)
		opened <- openErr
	}()
	waitUntilTheParentLockWaits(t, h)
	if _, err := tx.ExecContext(ctx, `UPDATE apps SET status = 'DELETING' WHERE project_id = $1 AND id = $2`, h.Project, app); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-opened; !errors.Is(err, apppreviews.ErrNotFound) {
		t.Fatalf("an open that waited on a delete still took a preview: %v", err)
	}
}

// waitUntilTheParentLockWaits returns once an open is blocked on the parent app's row lock.
func waitUntilTheParentLockWaits(t *testing.T, h *sitebuildstest.Harness) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := h.SQL().QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE 'SELECT COALESCE(a.container_id, pc.id) FROM apps a%FOR SHARE OF a'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the open never waited on the parent row")
}

func TestStore_OpenWritesTheAppsContainer(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	var want string
	if err := h.SQL().QueryRow(`SELECT COALESCE(container_id, '') FROM apps WHERE project_id = $1 AND id = $2`, h.Project, app).Scan(&want); err != nil || want == "" {
		t.Fatalf("the parent app must have a container: %q %v", want, err)
	}
	if _, err := store.Open(ctx, candidate(h.Project, app, 1), 3, 50); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := h.SQL().QueryRow(`SELECT COALESCE(container_id, '') FROM app_previews WHERE project_id = $1 AND app_id = $2 AND number = 1`, h.Project, app).Scan(&got); err != nil || got != want {
		t.Fatalf("preview container %q, want the app's %q (%v)", got, want, err)
	}
	// An app with no container of its own sits in a container-only project: the project is its container.
	const projectContainer = "prj-aaaaaaaaaaaa"
	if _, err := h.SQL().Exec(`INSERT INTO projects (id, org_id, name, status) VALUES ($1, 'org-pv', 'pv', 'ACTIVE') ON CONFLICT DO NOTHING`, projectContainer); err != nil {
		t.Fatal(err)
	}
	if _, err := h.SQL().Exec(`INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ($1, 'app-bare', 'app-bare', 'RUNNING', '{}', $1)`, projectContainer); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(ctx, candidate(projectContainer, "app-bare", 1), 3, 50); err != nil {
		t.Fatalf("an app in a container-only project: %v", err)
	}
	if err := h.SQL().QueryRow(`SELECT COALESCE(container_id, '') FROM app_previews WHERE project_id = $1 AND app_id = 'app-bare'`, projectContainer).Scan(&got); err != nil || got != projectContainer {
		t.Fatalf("preview container %q, want the project %q (%v)", got, projectContainer, err)
	}
}

func TestStore_FindByNumberAndMarkReady(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened, err := store.Open(ctx, candidate(h.Project, app, 14), 3, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	found, err := store.FindByNumber(ctx, h.Project, app, 14)
	if err != nil || found == nil || found.ID != opened.ID {
		t.Fatalf("found = %+v, %v", found, err)
	}
	if none, err := store.FindByNumber(ctx, h.Project, app, 15); err != nil || none != nil {
		t.Fatalf("an unknown pull request found %+v, %v", none, err)
	}
	if err := store.MarkReady(ctx, h.Project, opened.ID, "sha", ""); err != nil {
		t.Fatal(err)
	}
	ready, _ := store.Get(ctx, h.Project, app, opened.ID)
	if ready.Status != apppreviews.StatusReady || ready.DeployedSHA != "sha" {
		t.Fatalf("ready = %+v", ready)
	}
	if err := store.MarkRemoving(ctx, h.Project, opened.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkReady(ctx, h.Project, opened.ID, "sha", ""); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Fatalf("a removed preview became ready: %v", err)
	}
}

func TestStore_OfTwoConcurrentRemovalsOneClaimsAndOneIsRefused(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened, err := store.Open(ctx, candidate(h.Project, app, 41), 3, 50)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed, refused := 0, 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.ClaimRemoval(ctx, h.Project, opened.ID, apppreviews.RemovalGrace)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				claimed++
			case errors.Is(err, apppreviews.ErrRemoving):
				refused++
			default:
				t.Errorf("claim: %v", err)
			}
		}()
	}
	wg.Wait()
	if claimed != 1 || refused != 7 {
		t.Fatalf("claimed %d refused %d, want 1 and 7", claimed, refused)
	}
}

func TestStore_AReleasedClaimRestoresTheRowAndAStuckOneIsTakenOver(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened, err := store.Open(ctx, candidate(h.Project, app, 42), 3, 50)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := store.ClaimRemoval(ctx, h.Project, opened.ID, apppreviews.RemovalGrace)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseRemoval(ctx, h.Project, opened.ID, claim); err != nil {
		t.Fatal(err)
	}
	held, err := store.Get(ctx, h.Project, app, opened.ID)
	if err != nil || held.Status != apppreviews.StatusBuilding {
		t.Fatalf("after the release: %+v %v", held, err)
	}
	// A row another remover took since is not the claim's to restore.
	first, _ := store.ClaimRemoval(ctx, h.Project, opened.ID, apppreviews.RemovalGrace)
	if _, err := h.SQL().Exec(`UPDATE app_previews SET updated_at = NOW() + interval '1 second' WHERE id = $1`, opened.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseRemoval(ctx, h.Project, opened.ID, first); err != nil {
		t.Fatal(err)
	}
	if held, _ = store.Get(ctx, h.Project, app, opened.ID); held.Status != apppreviews.StatusRemoving {
		t.Fatalf("a row taken by another was restored: %+v", held)
	}
	// Past the grace a stuck removal is taken over.
	if _, err := h.SQL().Exec(`UPDATE app_previews SET updated_at = NOW() - interval '1 hour' WHERE id = $1`, opened.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimRemoval(ctx, h.Project, opened.ID, apppreviews.RemovalGrace); err != nil {
		t.Fatalf("a stuck removal was not taken over: %v", err)
	}
}

func TestStore_AnExpiredClaimIsDueAtOnceAndOnlyWhileItIsTheClaims(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened, err := store.Open(ctx, candidate(h.Project, app, 43), 3, 50)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := store.ClaimRemoval(ctx, h.Project, opened.ID, apppreviews.RemovalGrace)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ExpireRemoval(ctx, h.Project, opened.ID, claim, apppreviews.RemovalGrace); err != nil {
		t.Fatal(err)
	}
	if held, _ := store.Get(ctx, h.Project, app, opened.ID); held.Status != apppreviews.StatusRemoving {
		t.Fatalf("the row left REMOVING: %+v", held)
	}
	if _, err := store.ClaimRemoval(ctx, h.Project, opened.ID, apppreviews.RemovalGrace); err != nil {
		t.Fatalf("an expired claim was not taken over at once: %v", err)
	}
	// The first claim's mark is gone, so expiring with it touches nothing: the new claim is still inside its grace.
	if err := store.ExpireRemoval(ctx, h.Project, opened.ID, claim, apppreviews.RemovalGrace); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimRemoval(ctx, h.Project, opened.ID, apppreviews.RemovalGrace); !errors.Is(err, apppreviews.ErrRemoving) {
		t.Fatalf("a stale claim aged another's removal: %v", err)
	}
}

// EXC-660: a preview is settled once. Of two replicas that both finish the same wait, one wins the conditional update.
func TestStore_OfTwoReplicasSettlingOnePreviewOneWins(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened, err := store.Open(ctx, candidate(h.Project, app, 61), 3, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, lost := 0, 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := store.MarkReady(ctx, h.Project, opened.ID, "sha", "")
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				won++
			} else if errors.Is(err, apppreviews.ErrNotBuilding) {
				lost++
			} else {
				t.Errorf("mark ready: %v", err)
			}
		}()
	}
	wg.Wait()
	if won != 1 || lost != 7 {
		t.Fatalf("won %d lost %d, want 1 and 7", won, lost)
	}
}

func TestStore_ASettledOrMovedOnPreviewIsNotSettledAgain(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened, err := store.Open(ctx, candidate(h.Project, app, 62), 3, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkReady(ctx, h.Project, opened.ID, "older", ""); !errors.Is(err, apppreviews.ErrNotBuilding) {
		t.Fatalf("a build of an older commit made the preview ready: %v", err)
	}
	if err := store.FailBuilding(ctx, h.Project, opened.ID, "older", "", "boom"); !errors.Is(err, apppreviews.ErrNotBuilding) {
		t.Fatalf("a build of an older commit failed the preview: %v", err)
	}
	if err := store.FailBuilding(ctx, h.Project, opened.ID, "sha", "", "the deploy failed"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkReady(ctx, h.Project, opened.ID, "sha", ""); !errors.Is(err, apppreviews.ErrNotBuilding) {
		t.Fatalf("a failed preview became ready: %v", err)
	}
	failed, _ := store.Get(ctx, h.Project, app, opened.ID)
	if failed.Status != apppreviews.StatusFailed || failed.FailureReason != "the deploy failed" {
		t.Fatalf("failed = %+v", failed)
	}
	if err := store.MarkRemoving(ctx, h.Project, opened.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.FailBuilding(ctx, h.Project, opened.ID, "sha", "", "x"); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Fatalf("a removed preview was failed: %v", err)
	}
}
