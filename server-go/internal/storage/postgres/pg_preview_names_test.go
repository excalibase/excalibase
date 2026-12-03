//go:build integration

package postgres

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// seedPreview makes a running parent app and the running hidden app of its pull request 12.
func seedPreview(t *testing.T, store *Store, project string) {
	t.Helper()
	apps := apphost.NewPostgresAppStore(store.db)
	parent := &apphost.App{ID: "app-web", ProjectID: project, Name: "web", Image: "ghcr.io/acme/web:1", Port: 8080, Replicas: 1, Tier: domain.Free, Status: apphost.StatusRunning}
	if err := apps.Create(parent, 10); err != nil {
		t.Fatal(err)
	}
	preview, err := apphost.NewPreviewApp(parent, "prev-1", "abcdefghijklmnopqrstuvwxyz")
	if err != nil {
		t.Fatal(err)
	}
	preview.Status = apphost.StatusRunning
	if err := apps.CreatePreview(preview); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`INSERT INTO app_previews (id, app_id, project_id, number, hostname, status, commit_sha, created_by, created_at, updated_at)
		VALUES ('prev-1', 'app-web', $1, 12, 'pv-abcdefghijklmnopqrstuvwxyz.apps.test', 'READY', 'x', 'u', $2, $2)`, project, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// EXC-660: a preview's hidden app counts in the plan, but a person is shown which pull request it is, never its raw name.
func TestThePlanReportNamesAPreviewByItsPullRequest(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	newDatabase(t, store, "proj-pvn-one", org)
	seedPreview(t, store, "proj-pvn-one")
	report, err := store.PlanBudgetReport(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, service := range report.Services {
		if service.Kind == "app" {
			names = append(names, service.Name)
		}
		if strings.HasPrefix(service.Name, "pv-") {
			t.Errorf("the report names a preview by its address: %q", service.Name)
		}
	}
	if len(names) != 2 || !slices.Contains(names, "web") || !slices.Contains(names, "preview of web #12") {
		t.Fatalf("app names = %v, want web and preview of web #12", names)
	}
}

func TestCreditPausesAPreviewUnderItsPullRequestName(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	newDatabase(t, store, "proj-pvn-two", org)
	seedPreview(t, store, "proj-pvn-two")
	held, err := NewCreditZeroStore(store).Holdings(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, service := range held.Pausable {
		names = append(names, service.Name)
		if strings.HasPrefix(service.Name, "pv-") {
			t.Errorf("a pausable preview is named by its address: %q", service.Name)
		}
	}
	// The preview must be there at all, or the check above would pass over an empty list.
	if !slices.Contains(names, "preview of web #12") || !slices.Contains(names, "web") {
		t.Fatalf("pausable = %v, want web and preview of web #12", names)
	}
}
