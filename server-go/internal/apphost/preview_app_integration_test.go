//go:build integration

package apphost_test

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func previewOf(t *testing.T, parent *apphost.App, id string) *apphost.App {
	t.Helper()
	preview, err := apphost.NewPreviewApp(parent, id)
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
	listed, err := f.apps.List(f.project)
	if err != nil || len(listed) != 1 || listed[0].ID != parent.ID {
		t.Fatalf("List = %v, %v; want only the parent", listed, err)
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
	stored.Image = "registry.test/acme/web:2"
	if err := f.apps.Update(stored, stored.Version); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if listed, _ := f.apps.List(f.project); len(listed) != 1 {
		t.Fatalf("an updated preview app is listed: %v", listed)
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
	if got, _ := f.apps.Get(f.project, "pv-zzzzzzzzzz0123456789"); got != nil {
		t.Errorf("a refused preview app was stored: %+v", got)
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
