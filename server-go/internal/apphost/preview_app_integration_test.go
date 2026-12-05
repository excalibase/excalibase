//go:build integration

package apphost_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// labelOf maps an id to a valid 26-character label, distinct per id.
func labelOf(id string) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
	out := make([]byte, 26)
	for i := range out {
		out[i] = 'a'
		if i < len(id) {
			out[i] = alphabet[int(id[i])%32]
		}
	}
	return string(out)
}

func previewOf(t *testing.T, parent *apphost.App, id string) *apphost.App {
	t.Helper()
	label := labelOf(id)
	preview, err := apphost.NewPreviewApp(parent, id, label)
	if err != nil {
		t.Fatal(err)
	}
	return preview
}

// A preview is a real app row, so every guard of an app applies to it, but it is not one the project made.
func TestCreatePreview_IsHiddenFromTheListAndTheAppCap(t *testing.T) {
	f := newBudgetFixture(t, "pvhidden", 10000)
	parent := f.add(t, "parent", 1, apphost.StatusRunning)
	preview := previewOf(t, parent, "0123456789abcdef0123")

	if err := f.apps.CreatePreview(preview); err != nil {
		t.Fatalf("CreatePreview: %v", err)
	}
	own, err := f.apps.ListOwn(f.project)
	if err != nil || len(own) != 1 || own[0].ID != parent.ID {
		t.Fatalf("ListOwn = %v, %v; want only the parent", own, err)
	}
	// The platform's own reads see the preview: it holds a container, so quota, stop and limits must reach it.
	all, err := f.apps.List(f.project)
	if err != nil || len(all) != 2 {
		t.Fatalf("List = %v, %v; want the parent and the preview", all, err)
	}
	if err := f.apps.Create(sampleApp(f.project, "second", "second"), 2); err != nil {
		t.Fatalf("a preview took a slot of the project's app cap: %v", err)
	}
	got, err := f.apps.Get(f.project, preview.ID)
	if err != nil || got == nil || got.PreviewOf != parent.ID {
		t.Fatalf("Get preview = %+v, %v", got, err)
	}
}

func TestCreatePreview_StaysHiddenAfterAnUpdate(t *testing.T) {
	f := newBudgetFixture(t, "pvupdate", 10000)
	parent := f.add(t, "parent", 1, apphost.StatusRunning)
	preview := previewOf(t, parent, "abcdefghij0123456789")
	if err := f.apps.CreatePreview(preview); err != nil {
		t.Fatal(err)
	}
	stored, _ := f.apps.Get(f.project, preview.ID)
	stored.Image = "ghcr.io/acme/web:2"
	if err := f.apps.Update(stored, stored.Version); err != nil {
		t.Fatalf("Update: %v", err)
	}
	own, err := f.apps.ListOwn(f.project)
	if err != nil || len(own) != 1 {
		t.Fatalf("an updated preview app is listed (%v): %v", err, own)
	}
}

func TestCreatePreview_PlanBudgetCountsItAndRefuses(t *testing.T) {
	f := newBudgetFixture(t, "pvbudget", 1000)
	parent := f.add(t, "parent", 1, apphost.StatusRunning)
	// The parent already holds 1000m; a preview's 250m has no room.
	err := f.apps.CreatePreview(previewOf(t, parent, "zzzzzzzzzz0123456789"))
	if !isBudgetRefusal(err) {
		t.Fatalf("err = %v, want a plan budget refusal", err)
	}
	if got, err := f.apps.Get(f.project, "pv-zzzzzzzzzz0123456789"); err != nil || got != nil {
		t.Errorf("a refused preview app was stored (%v): %+v", err, got)
	}
}

func TestCreate_OnlyThePreviewPathMakesAPreviewApp(t *testing.T) {
	f := newBudgetFixture(t, "pvonly", 10000)
	parent := f.add(t, "parent", 1, apphost.StatusRunning)
	preview := previewOf(t, parent, "qqqqqqqqqq0123456789")
	if err := f.apps.Create(preview, 5); !errors.Is(err, apphost.ErrPreviewAppPath) {
		t.Errorf("Create of a preview app: err = %v", err)
	}
	ordinary := sampleApp(f.project, "ordinary", "ordinary")
	if err := f.apps.CreatePreview(ordinary); !errors.Is(err, apphost.ErrPreviewAppPath) {
		t.Errorf("CreatePreview of an ordinary app: err = %v", err)
	}
}

// A parent cannot be deleted while a preview app of it exists, but a project's apps go together. The store holds
// this itself (no foreign key: the previous release must run against the schema).
func TestPreviewApp_ParentStaysWhileItsPreviewDoes(t *testing.T) {
	f := newBudgetFixture(t, "pvparent", 10000)
	parent := f.add(t, "parent", 1, apphost.StatusRunning)
	preview := previewOf(t, parent, "mmmmmmmmmm0123456789")
	if err := f.apps.CreatePreview(preview); err != nil {
		t.Fatal(err)
	}
	if _, err := f.apps.Transition(f.project, parent.ID, apphost.AllStatuses(), apphost.StatusDeleting); err != nil {
		t.Fatal(err)
	}
	if err := f.apps.Delete(f.project, parent.ID); !errors.Is(err, apphost.ErrPreviewsRemain) {
		t.Fatalf("deleting the parent of a running preview: %v, want ErrPreviewsRemain", err)
	}
	if got, _ := f.apps.Get(f.project, parent.ID); got == nil {
		t.Fatal("the parent row went with its preview left")
	}
	removed, err := f.apps.PurgeProjectApps(f.project)
	if err != nil || removed != 2 {
		t.Fatalf("purge removed %d, %v; want the parent and its preview together", removed, err)
	}
}

// A preview app is made only while its parent is there and not being deleted: the row lock on the parent
// orders it against the delete.
func TestCreatePreview_RefusesAParentThatIsGoneOrBeingDeleted(t *testing.T) {
	f := newBudgetFixture(t, "pvgone", 10000)
	parent := f.add(t, "parent", 1, apphost.StatusRunning)
	if _, err := f.apps.Transition(f.project, parent.ID, apphost.AllStatuses(), apphost.StatusDeleting); err != nil {
		t.Fatal(err)
	}
	if err := f.apps.CreatePreview(previewOf(t, parent, "dddddddddd0123456789")); !errors.Is(err, apphost.ErrPreviewParentGone) {
		t.Fatalf("a preview of a deleting parent: %v", err)
	}
	orphan := previewOf(t, parent, "eeeeeeeeee0123456789")
	orphan.PreviewOf = "app-never-existed"
	if err := f.apps.CreatePreview(orphan); !errors.Is(err, apphost.ErrPreviewParentGone) {
		t.Fatalf("a preview of a parent that does not exist: %v", err)
	}
}

func TestSlotHolders_NameNoPreview(t *testing.T) {
	f := newBudgetFixture(t, "pvholders", 10000)
	parent := f.add(t, "parent", 1, apphost.StatusRunning)
	if err := f.apps.CreatePreview(previewOf(t, parent, "hhhhhhhhhh0123456789")); err != nil {
		t.Fatal(err)
	}
	err := f.apps.Create(sampleApp(f.project, "extra", "extra"), 1)
	var limit apphost.AppLimitError
	if !errors.As(err, &limit) || len(limit.Holders) != 1 || limit.Holders[0].Name != parent.Name {
		t.Fatalf("err = %v, want the cap naming only the parent", err)
	}
}

// A delete that finds a preview being made waits for it, then refuses: the parent row lock orders the two. A
// preview app insert holds FOR SHARE on the parent; the delete wants FOR UPDATE, so it cannot pass the insert.
func TestPreviewApp_ADeleteWaitsForAPreviewBeingMadeThenRefuses(t *testing.T) {
	f := newBudgetFixture(t, "pvrace", 10000)
	parent := f.add(t, "parent", 1, apphost.StatusRunning)
	if _, err := f.apps.Transition(f.project, parent.ID, apphost.AllStatuses(), apphost.StatusDeleting); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx, err := sharedDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM apps WHERE project_id = $1 AND id = $2 FOR SHARE`, f.project, parent.ID); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- f.apps.Delete(f.project, parent.ID) }()
	waitForALockWaitOn(t, "FOR UPDATE")
	if _, err := tx.ExecContext(ctx, `INSERT INTO apps (project_id, id, name, status, doc, preview_of, container_id) VALUES ($1, 'pv-raceraceraceracerace', 'pv-race', 'RUNNING', '{}', $2, (SELECT container_id FROM database_instances WHERE project_id = $1))`, f.project, parent.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; !errors.Is(err, apphost.ErrPreviewsRemain) {
		t.Fatalf("a delete that waited on a preview being made: %v, want ErrPreviewsRemain", err)
	}
	if got, _ := f.apps.Get(f.project, parent.ID); got == nil {
		t.Fatal("the parent row went while its preview was being made")
	}
}

func waitForALockWaitOn(t *testing.T, clause string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := sharedDB.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%' || $1 || '%'`, clause).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("nothing waited on a lock with %q", clause)
}
