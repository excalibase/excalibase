//go:build integration

package apppreviews_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitebuildstest"
)

const (
	idleFor   = 14 * 24 * time.Hour
	stuckFor  = apppreviews.RemovalGrace
	longAgo   = 30 * 24 * time.Hour
	someTimes = 8
)

func ageRow(t *testing.T, h *sitebuildstest.Harness, id string, age time.Duration) {
	t.Helper()
	if _, err := h.SQL().Exec(`UPDATE app_previews SET updated_at = NOW() - $2::interval WHERE id = $1`, id, age.String()); err != nil {
		t.Fatalf("age the preview: %v", err)
	}
}

func dueIDs(t *testing.T, store *apppreviews.PostgresStore) []string {
	t.Helper()
	due, err := store.Due(context.Background(), idleFor, stuckFor, 50)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(due))
	for _, preview := range due {
		ids = append(ids, preview.ID)
	}
	return ids
}

func TestStore_DueFindsIdlePreviewsAndStuckRemovalsOnly(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	if _, err := h.SQL().Exec(`DELETE FROM app_previews`); err != nil {
		t.Fatal(err)
	}
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	opened := map[int]*apppreviews.Preview{}
	for number := 1; number <= 4; number++ {
		preview, err := store.Open(ctx, candidate(h.Project, app, number), 10, 100_000)
		if err != nil {
			t.Fatal(err)
		}
		opened[number] = preview
	}
	ageRow(t, h, opened[1].ID, longAgo)      // idle
	ageRow(t, h, opened[2].ID, 24*time.Hour) // pushed yesterday: not idle
	if err := store.MarkRemoving(ctx, h.Project, opened[3].ID); err != nil {
		t.Fatal(err) // removal in progress, just now: not due
	}
	if err := store.MarkRemoving(ctx, h.Project, opened[4].ID); err != nil {
		t.Fatal(err)
	}
	ageRow(t, h, opened[4].ID, time.Hour) // a removal that never finished: due
	got := dueIDs(t, store)
	if len(got) != 2 || got[0] != opened[1].ID || got[1] != opened[4].ID {
		t.Fatalf("due = %v, want the idle preview and the stuck removal, oldest first", got)
	}
}

func TestStore_ClaimTakesADuePreviewOnceAndNotAFreshOne(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	idle, err := store.Open(ctx, candidate(h.Project, app, 1), 10, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	pushed, err := store.Open(ctx, candidate(h.Project, app, 2), 10, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	ageRow(t, h, idle.ID, longAgo)
	if err := store.Claim(ctx, h.Project, pushed.ID, idleFor, stuckFor); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Errorf("a preview pushed to meanwhile was claimed: %v", err)
	}
	var claimed, refused int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range someTimes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := store.Claim(ctx, h.Project, idle.ID, idleFor, stuckFor)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				claimed++
			case errors.Is(err, apppreviews.ErrNotFound):
				refused++
			default:
				t.Errorf("claim: %v", err)
			}
		}()
	}
	wg.Wait()
	if claimed != 1 || refused != someTimes-1 {
		t.Fatalf("claimed %d refused %d, want exactly one remover", claimed, refused)
	}
	held, err := store.Get(ctx, h.Project, app, idle.ID)
	if err != nil || held.Status != apppreviews.StatusRemoving {
		t.Fatalf("held = %+v, %v", held, err)
	}
	if _, err := store.Open(ctx, candidate(h.Project, app, 1), 10, 100_000); !errors.Is(err, apppreviews.ErrRemoving) {
		t.Errorf("a push to a claimed preview: %v", err)
	}
}

func TestStore_ClaimNeverReachesAnotherProjectsPreview(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app := h.AddApp(h.Project)
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	idle, err := store.Open(ctx, candidate(h.Project, app, 1), 10, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	ageRow(t, h, idle.ID, longAgo)
	if err := store.Claim(ctx, "proj-other", idle.ID, idleFor, stuckFor); !errors.Is(err, apppreviews.ErrNotFound) {
		t.Fatalf("claim from another project: %v", err)
	}
	held, err := store.Get(ctx, h.Project, app, idle.ID)
	if err != nil || held.Status == apppreviews.StatusRemoving {
		t.Fatalf("held = %+v, %v", held, err)
	}
}

func TestStore_ListProjectIsScopedToTheProject(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app, other := h.AddApp(h.Project), h.AddApp("proj-neighbour")
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	for _, preview := range []*apppreviews.Preview{candidate(h.Project, app, 1), candidate(h.Project, app, 2), candidate("proj-neighbour", other, 1)} {
		if _, err := store.Open(ctx, preview, 10, 100_000); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := store.ListProject(ctx, h.Project)
	if err != nil || len(listed) != 2 {
		t.Fatalf("listed %d, %v", len(listed), err)
	}
	for _, preview := range listed {
		if preview.ProjectID != h.Project {
			t.Errorf("another project's preview listed: %+v", preview)
		}
	}
}

func TestStore_PreviewIDsAreTheProjectsOwnLivePreviewsAndNeverARemoval(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	app, other := h.AddApp(h.Project), h.AddApp("proj-neighbour")
	store := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	want := map[string]bool{}
	for _, preview := range []*apppreviews.Preview{candidate(h.Project, app, 1), candidate(h.Project, app, 2), candidate("proj-neighbour", other, 1)} {
		opened, err := store.Open(ctx, preview, 10, 100_000)
		if err != nil {
			t.Fatal(err)
		}
		if preview.ProjectID == h.Project {
			want[opened.ID] = true
		}
	}
	removing := firstKey(want)
	if err := store.MarkRemoving(ctx, h.Project, removing); err != nil {
		t.Fatal(err)
	}
	ids, err := store.PreviewIDs(ctx, h.Project)
	if err != nil || len(ids) != 1 {
		t.Fatalf("ids %v, %v", ids, err)
	}
	for _, id := range ids {
		if id == removing {
			t.Errorf("a preview being removed keeps its login: %s", id)
		}
		if !want[id] {
			t.Errorf("an id that is not this project's: %s", id)
		}
	}
}

func firstKey(set map[string]bool) string {
	for key := range set {
		return key
	}
	return ""
}
