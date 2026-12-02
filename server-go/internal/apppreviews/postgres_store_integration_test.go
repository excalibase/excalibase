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
