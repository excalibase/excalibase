//go:build integration

package sitebuilds_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/gitprovider"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitebuildstest"
)

// previewsOfBothKinds makes one site preview and one app preview in the same project, and answers their ids and the app's.
func previewsOfBothKinds(t *testing.T) (h *sitebuildstest.Harness, appID, sitePreview, appPreview string) {
	t.Helper()
	h = sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true, AppPreviews: true, Previews: true})
	h.Connect()
	h.RunAll()
	if _, err := h.Service.SetPreviewMode(context.Background(), h.Project, h.Site.ID, sitebuilds.PreviewModeBranches); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Push("feat/a", featSHA, "d-mig-site-"+uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	appID = h.AddApp(h.Project)
	h.ConnectApp(appID, sitebuilds.AppSettings{Branch: "main", Builder: sitebuilds.AppBuilderDockerfile})
	if _, err := h.Service.SetAppPreviewMode(context.Background(), h.Project, appID, sitebuilds.PreviewModePullRequests); err != nil {
		t.Fatal(err)
	}
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(5, true, prSHA, h.SiteRepo))
	if _, err := h.DeliverPullRequest(gitprovider.PullRequestOpened, 5, prSHA, h.SiteRepo, "d-mig-app-"+uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	h.RunAll()
	onlySite := onlyPreview(t, h)
	held := appPreviewsOf(t, h, appID)
	if len(held) != 1 {
		t.Fatalf("app previews = %+v", held)
	}
	return h, appID, onlySite.ID, held[0].ID
}

const insertPreviewBuild = `INSERT INTO site_builds (id, kind, site_id, app_id, project_id, status, trigger, commit_sha, settings,
	cpu_millis, memory, disk, timeout_seconds, project_concurrency, requested_by, preview_id)
	VALUES ($1, $2, $3, $4, $5, 'QUEUED', 'preview', 'x', '{}', 1, '1Gi', '1Gi', 1, 1, 'u', $6)`

// Replacing the foreign key with a trigger must keep refusing a build that names no preview of its own kind.
func TestMigration_ABuildNamesOnlyAPreviewOfItsOwnKind(t *testing.T) {
	h, appID, sitePreview, appPreview := previewsOfBothKinds(t)
	for name, tc := range map[string]struct {
		kind    string
		site    any
		app     any
		preview string
	}{
		"a preview that does not exist":     {"site", h.Site.ID, nil, uuid.NewString()},
		"an app build of a site preview":    {"app", nil, appID, sitePreview},
		"a site build of an app preview":    {"site", h.Site.ID, nil, appPreview},
		"an app build of a missing preview": {"app", nil, appID, uuid.NewString()},
	} {
		_, err := h.SQL().Exec(insertPreviewBuild, uuid.NewString(), tc.kind, tc.site, tc.app, h.Project, tc.preview)
		var refused *pq.Error
		if !errors.As(err, &refused) || refused.Code != "23503" {
			t.Errorf("%s: %v, want a foreign key violation", name, err)
		}
	}
	for name, tc := range map[string]struct {
		kind    string
		site    any
		app     any
		preview string
	}{"a site build of a site preview": {"site", h.Site.ID, nil, sitePreview}, "an app build of an app preview": {"app", nil, appID, appPreview}} {
		if _, err := h.SQL().Exec(insertPreviewBuild, uuid.NewString(), tc.kind, tc.site, tc.app, h.Project, tc.preview); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A preview's builds go with it, whichever kind it is, and only its own.
func TestMigration_APreviewTakesItsOwnBuildsWithIt(t *testing.T) {
	h, appID, sitePreview, appPreview := previewsOfBothKinds(t)
	if _, err := h.SQL().Exec(insertPreviewBuild, uuid.NewString(), "site", h.Site.ID, nil, h.Project, sitePreview); err != nil {
		t.Fatal(err)
	}
	if _, err := h.SQL().Exec(insertPreviewBuild, uuid.NewString(), "app", nil, appID, h.Project, appPreview); err != nil {
		t.Fatal(err)
	}
	if _, err := h.SQL().Exec(`DELETE FROM site_previews WHERE id = $1`, sitePreview); err != nil {
		t.Fatal(err)
	}
	if got := count(t, h, `SELECT COUNT(*) FROM site_builds WHERE preview_id = $1`, sitePreview); got != 0 {
		t.Errorf("%d builds of a deleted site preview remain", got)
	}
	if got := count(t, h, `SELECT COUNT(*) FROM site_builds WHERE preview_id = $1`, appPreview); got == 0 {
		t.Error("deleting a site preview took an app preview's builds")
	}
	if _, err := h.SQL().Exec(`DELETE FROM app_previews WHERE id = $1`, appPreview); err != nil {
		t.Fatal(err)
	}
	if got := count(t, h, `SELECT COUNT(*) FROM site_builds WHERE preview_id = $1`, appPreview); got != 0 {
		t.Errorf("%d builds of a deleted app preview remain", got)
	}
}

// One running build per app, and per preview of it: a preview builds beside the app's own build, not beside itself.
func TestMigration_AnAppAndItsPreviewMayBothBuildButNotTwiceEach(t *testing.T) {
	h, appID, _, appPreview := previewsOfBothKinds(t)
	const running = `INSERT INTO site_builds (id, kind, app_id, project_id, status, trigger, commit_sha, settings,
		cpu_millis, memory, disk, timeout_seconds, project_concurrency, requested_by, preview_id)
		VALUES ($1, 'app', $2, $3, 'RUNNING', 'push', 'x', '{}', 1, '1Gi', '1Gi', 1, 1, 'u', $4)`
	var noPreview any
	steps := []struct {
		name    string
		preview any
		ok      bool
	}{{"the app's own build", noPreview, true}, {"a preview's build beside it", appPreview, true},
		{"a second build of the app itself", noPreview, false}, {"a second build of the same preview", appPreview, false}}
	for _, step := range steps {
		_, err := h.SQL().Exec(running, uuid.NewString(), appID, h.Project, step.preview)
		if step.ok && err != nil {
			t.Errorf("%s was refused: %v", step.name, err)
		}
		var refused *pq.Error
		if !step.ok && (!errors.As(err, &refused) || refused.Code != "23505") {
			t.Errorf("%s: %v, want a unique violation", step.name, err)
		}
	}
}

// Each kind's cleanup takes only its own kind's builds, even where a site preview and an app preview share an id,
// whichever of the two is deleted first.
func TestMigration_ACleanupNeverTakesTheOtherKindsBuilds(t *testing.T) {
	for _, deleteFirst := range []string{"site_previews", "app_previews"} {
		t.Run(deleteFirst+" first", func(t *testing.T) {
			h, appID, sitePreview, appPreview := previewsOfBothKinds(t)
			if _, err := h.SQL().Exec(`UPDATE app_previews SET id = $1 WHERE id = $2`, sitePreview, appPreview); err != nil {
				t.Fatal(err)
			}
			if _, err := h.SQL().Exec(insertPreviewBuild, uuid.NewString(), "site", h.Site.ID, nil, h.Project, sitePreview); err != nil {
				t.Fatal(err)
			}
			if _, err := h.SQL().Exec(insertPreviewBuild, uuid.NewString(), "app", nil, appID, h.Project, sitePreview); err != nil {
				t.Fatal(err)
			}
			if _, err := h.SQL().Exec(`DELETE FROM `+deleteFirst+` WHERE id = $1`, sitePreview); err != nil {
				t.Fatal(err)
			}
			survivor := map[string]string{"site_previews": "app", "app_previews": "site"}[deleteFirst]
			if got := count(t, h, `SELECT COUNT(*) FROM site_builds WHERE kind = $1 AND preview_id = $2`, survivor, sitePreview); got == 0 {
				t.Errorf("deleting a %s row took the %s build with the same id", deleteFirst, survivor)
			}
			taken := map[string]string{"site_previews": "site", "app_previews": "app"}[deleteFirst]
			if got := count(t, h, `SELECT COUNT(*) FROM site_builds WHERE kind = $1 AND preview_id = $2`, taken, sitePreview); got != 0 {
				t.Errorf("%d %s builds of the deleted preview remain", got, taken)
			}
		})
	}
}

// The check on a build's preview holds the preview's row: a preview deleted while the build is still being
// written waits for it, then takes the build with it, so no build is left pointing at nothing.
func TestMigration_APreviewDeletedWhileABuildIsBeingWrittenTakesThatBuild(t *testing.T) {
	h, appID, _, appPreview := previewsOfBothKinds(t)
	ctx := context.Background()
	tx, err := h.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	buildID := uuid.NewString()
	if _, err := tx.ExecContext(ctx, insertPreviewBuild, buildID, "app", nil, appID, h.Project, appPreview); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() {
		_, deleteErr := h.SQL().Exec(`DELETE FROM app_previews WHERE id = $1`, appPreview)
		deleted <- deleteErr
	}()
	select {
	case err := <-deleted:
		t.Fatalf("the preview was deleted while a build naming it was uncommitted: %v", err)
	case <-time.After(700 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if got := count(t, h, `SELECT COUNT(*) FROM site_builds WHERE id = $1`, buildID); got != 0 {
		t.Error("a build was left pointing at a deleted preview")
	}
}
