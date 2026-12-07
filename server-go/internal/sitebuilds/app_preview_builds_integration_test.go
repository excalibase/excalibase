//go:build integration

package sitebuilds_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitebuildstest"
)

// previewsOfBothKinds makes one site preview and one app preview in the same project, and answers their ids and the app's.
func previewsOfBothKinds(t *testing.T) (h *sitebuildstest.Harness, appID, sitePreview, appPreview string) {
	t.Helper()
	h = sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true, AppPreviews: true, Previews: true})
	h.Connect()
	h.RunUntilQuiet()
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
	h.RunUntilQuiet()
	onlySite := onlyPreview(t, h)
	held := appPreviewsOf(t, h, appID)
	if len(held) != 1 {
		t.Fatalf("app previews = %+v", held)
	}
	return h, appID, onlySite.ID, held[0].ID
}

const insertAppPreviewBuild = `INSERT INTO site_builds (id, kind, app_id, project_id, status, trigger, commit_sha, settings,
	cpu_millis, memory, disk, timeout_seconds, project_concurrency, requested_by, app_preview_id, container_id)
	VALUES ($1, 'app', $2, $3, $4, 'preview', 'x', '{}', 1, '1Gi', '1Gi', 1, 1, 'u', $5, (SELECT container_id FROM apps WHERE project_id = $3 AND id = $2))`

// A build of an app preview that is already gone is not queued: nothing is built for a deleted preview.
func TestEnqueue_ABuildOfAnAppPreviewThatIsGoneIsNotQueued(t *testing.T) {
	h, appID, _, appPreview := previewsOfBothKinds(t)
	store := sitebuilds.NewPostgresStore(h.SQL())
	newBuild := func(preview string) *sitebuilds.Build {
		return &sitebuilds.Build{ID: uuid.NewString(), Kind: sitebuilds.KindApp, AppID: appID, ProjectID: h.Project,
			Status: sitebuilds.StatusQueued, Trigger: sitebuilds.TriggerPreview, CommitSHA: "x", PreviewID: preview,
			Limits: sitebuilds.Limits{CPUMillis: 1, Memory: "1Gi", Disk: "1Gi", TimeoutSeconds: 1, ProjectConcurrency: 1}, RequestedBy: "u", CreatedAt: time.Now()}
	}
	if queued, err := store.Enqueue(context.Background(), newBuild(uuid.NewString()), 10); err != nil || queued {
		t.Fatalf("a build of a preview that does not exist: queued %v, %v", queued, err)
	}
	if queued, err := store.Enqueue(context.Background(), newBuild(appPreview), 10); err != nil || !queued {
		t.Fatalf("a build of a preview that exists: queued %v, %v", queued, err)
	}
	if err := apppreviews.NewPostgresStore(h.SQL()).MarkRemoving(context.Background(), h.Project, appPreview); err != nil {
		t.Fatal(err)
	}
	if queued, err := store.Enqueue(context.Background(), newBuild(appPreview), 10); err != nil || queued {
		t.Fatalf("a build of a preview being removed: queued %v, %v", queued, err)
	}
}

// A build holds only the preview of its own project and app: a preview named from another project or another app of
// the same project is not held, so a build can neither reach nor keep alive a preview that is not its own.
func TestHoldAppPreview_OnlyTheBuildsOwnProjectAndApp(t *testing.T) {
	h, appID, _, appPreview := previewsOfBothKinds(t)
	otherApp := h.AddApp(h.Project)
	for name, tc := range map[string]struct {
		project, app string
		held         bool
	}{
		"its own project and app":         {h.Project, appID, true},
		"another project":                 {"proj-other-" + uuid.NewString()[:8], appID, false},
		"another app of the same project": {h.Project, otherApp, false},
	} {
		build := &sitebuilds.Build{Kind: sitebuilds.KindApp, ProjectID: tc.project, AppID: tc.app, PreviewID: appPreview}
		held, err := sitebuilds.HoldAppPreviewForTest(context.Background(), h.SQL(), build)
		if err != nil || held != tc.held {
			t.Errorf("%s: held %v, %v; want %v", name, held, err, tc.held)
		}
	}
}

// An app preview's builds go with it, and only its own: a site preview's builds are not touched.
func TestAppPreviewStore_DeleteTakesItsOwnBuildsWithIt(t *testing.T) {
	h, appID, sitePreview, appPreview := previewsOfBothKinds(t)
	if count(t, h, `SELECT COUNT(*) FROM site_builds WHERE preview_id = $1`, sitePreview) == 0 {
		t.Fatal("the site preview has no build to keep")
	}
	if _, err := h.SQL().Exec(insertAppPreviewBuild, uuid.NewString(), appID, h.Project, "SUCCEEDED", appPreview); err != nil {
		t.Fatal(err)
	}
	if err := apppreviews.NewPostgresStore(h.SQL()).Delete(context.Background(), h.Project, appPreview); err != nil {
		t.Fatal(err)
	}
	if got := count(t, h, `SELECT COUNT(*) FROM site_builds WHERE app_preview_id = $1`, appPreview); got != 0 {
		t.Errorf("%d builds of a deleted app preview remain", got)
	}
	if count(t, h, `SELECT COUNT(*) FROM site_builds WHERE preview_id = $1`, sitePreview) == 0 {
		t.Error("deleting an app preview took a site preview's builds")
	}
}

// One running build per app, a preview's included: a preview waits for the app's own build and for the app's other previews.
func TestMigration_AnAppRunsOneBuildAtATimePreviewsIncluded(t *testing.T) {
	h, appID, _, appPreview := previewsOfBothKinds(t)
	if _, err := h.SQL().Exec(insertAppPreviewBuild, uuid.NewString(), appID, h.Project, "RUNNING", appPreview); err != nil {
		t.Fatal(err)
	}
	_, err := h.SQL().Exec(insertAppPreviewBuild, uuid.NewString(), appID, h.Project, "RUNNING", appPreview)
	var refused *pq.Error
	if !errors.As(err, &refused) || refused.Code != "23505" {
		t.Errorf("a second running build of the app: %v, want a unique violation", err)
	}
}

// An app's preview build is not claimed while the app has any build running, and is once it has none.
func TestClaim_AnAppPreviewBuildWaitsForTheAppsRunningBuild(t *testing.T) {
	h, appID, _, appPreview := previewsOfBothKinds(t)
	store := sitebuilds.NewPostgresStore(h.SQL())
	runningID, queuedID := uuid.NewString(), uuid.NewString()
	if _, err := h.SQL().Exec(insertAppPreviewBuild, runningID, appID, h.Project, "RUNNING", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.SQL().Exec(insertAppPreviewBuild, queuedID, appID, h.Project, "QUEUED", appPreview); err != nil {
		t.Fatal(err)
	}
	if claimsBuild(t, store, queuedID) {
		t.Fatal("a preview build was claimed while the app's own build was running")
	}
	if _, err := h.SQL().Exec(`UPDATE site_builds SET status = 'SUCCEEDED' WHERE id = $1`, runningID); err != nil {
		t.Fatal(err)
	}
	if !claimsBuild(t, store, queuedID) {
		t.Fatal("the preview build was not claimed once the app had no build running")
	}
}

// A build being queued holds its preview: the preview's delete waits for the build to commit, then takes it, so no
// build is left naming a preview that is gone.
func TestAppPreviewStore_DeleteWaitsForABuildBeingQueuedThenTakesIt(t *testing.T) {
	h, appID, _, appPreview := previewsOfBothKinds(t)
	ctx := context.Background()
	tx, err := h.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM app_previews WHERE id = $1 FOR KEY SHARE`, appPreview); err != nil {
		t.Fatal(err)
	}
	buildID := uuid.NewString()
	if _, err := tx.ExecContext(ctx, insertAppPreviewBuild, buildID, appID, h.Project, "QUEUED", appPreview); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- apppreviews.NewPostgresStore(h.SQL()).Delete(ctx, h.Project, appPreview) }()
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
	if count(t, h, `SELECT COUNT(*) FROM site_builds WHERE id = $1`, buildID) != 0 {
		t.Error("a build was left naming a deleted preview")
	}
}

// claimsBuild claims builds in turn until it finds id (true) or none is claimable (false).
func claimsBuild(t *testing.T, store *sitebuilds.PostgresStore, id string) bool {
	t.Helper()
	for range 200 {
		claimed, err := store.ClaimNext(context.Background(), 1000, "holder", time.Now().Add(time.Minute), []string{sitebuilds.KindApp})
		if err != nil {
			t.Fatal(err)
		}
		if claimed == nil {
			return false
		}
		if claimed.ID == id {
			return true
		}
	}
	return false
}

type finishedBuildRow struct {
	id, appID, preview, status, commit, deploy string
	finished, created                          time.Duration
}

// insertFinishedAppPreviewBuild writes a finished build of the preview, finished the given time ago, with or without a deploy.
func insertFinishedAppPreviewBuild(t *testing.T, h *sitebuildstest.Harness, row finishedBuildRow) {
	t.Helper()
	if _, err := h.SQL().Exec(`INSERT INTO site_builds (id, kind, app_id, project_id, status, trigger, commit_sha, settings, cpu_millis, memory,
		disk, timeout_seconds, project_concurrency, requested_by, app_preview_id, container_id, deploy_id, finished_at, created_at)
		VALUES ($1, 'app', $2, $3, $4, 'preview', $5, '{}', 1, '1Gi', '1Gi', 1, 1, 'u', $6,
		(SELECT container_id FROM apps WHERE project_id = $3 AND id = $2), NULLIF($7, ''), NOW() - make_interval(secs => $8), NOW() - make_interval(secs => $9))`,
		row.id, row.appID, h.Project, row.status, row.commit, row.preview, row.deploy, row.finished.Seconds(), row.created.Seconds()); err != nil {
		t.Fatal(err)
	}
}

func waitingPreviewBuildIDs(t *testing.T, store *sitebuilds.PostgresStore, before time.Time) map[string]bool {
	t.Helper()
	builds, err := store.PreviewDeploysWaiting(context.Background(), before)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, build := range builds {
		ids[build.ID] = true
	}
	return ids
}

// EXC-660: the deploys a restart cut the wait on are the finished builds whose preview still builds their commit.
func TestPreviewDeploysWaiting_OnlyABuildWhosePreviewStillBuildsItsCommit(t *testing.T) {
	h, appID, _, appPreview := previewsOfBothKinds(t)
	store := sitebuilds.NewPostgresStore(h.SQL())
	ctx := context.Background()
	held, err := apppreviews.NewPostgresStore(h.SQL()).Get(ctx, h.Project, appID, appPreview)
	if err != nil || held == nil {
		t.Fatalf("preview %v %v", held, err)
	}
	// The harness's own build settled the preview; it is made to build again, as a new push would.
	if _, err := h.SQL().Exec(`UPDATE app_previews SET status = 'BUILDING', deployed_sha = NULL WHERE id = $1`, appPreview); err != nil {
		t.Fatal(err)
	}
	// Created ahead of the harness's own build, so that w-wanted is the newest build of the preview.
	insert := func(id, status, commit, deploy string) {
		created := -time.Minute
		if id != "w-wanted" {
			created = time.Minute
		}
		insertFinishedAppPreviewBuild(t, h, finishedBuildRow{id: id, appID: appID, preview: appPreview, status: status, commit: commit, deploy: deploy, finished: time.Minute, created: created})
	}
	insert("w-wanted", "SUCCEEDED", held.CommitSHA, "dep-1")
	insert("w-other-commit", "SUCCEEDED", "another", "dep-2")
	insert("w-failed", "FAILED", held.CommitSHA, "dep-3")
	got := waitingPreviewBuildIDs(t, store, time.Now())
	if !got["w-wanted"] || got["w-other-commit"] || got["w-failed"] {
		t.Fatalf("waiting = %v", got)
	}
	if waitingPreviewBuildIDs(t, store, time.Now().Add(-time.Hour))["w-wanted"] {
		t.Fatal("a build finished a minute ago was listed for one finished before an hour ago")
	}
	if err := apppreviews.NewPostgresStore(h.SQL()).MarkReady(ctx, h.Project, appPreview, held.CommitSHA, ""); err != nil {
		t.Fatal(err)
	}
	if waitingPreviewBuildIDs(t, store, time.Now())["w-wanted"] {
		t.Fatal("a preview already ready is still waited on")
	}
}

// Push A, then B, then A again (created ahead of the harness's own build, so these are the newest): the first A build's deploy still reads healthy, but B and the second A are newer. Only the
// newest build of a preview is waited on or may settle it, so the old A cannot make the preview ready or fail it.
func TestPreviewDeploys_OnlyTheNewestBuildOfAPreviewIsWaitedOnAndMaySettleIt(t *testing.T) {
	h, appID, _, appPreview := previewsOfBothKinds(t)
	store := sitebuilds.NewPostgresStore(h.SQL())
	previews := apppreviews.NewPostgresStore(h.SQL())
	ctx := context.Background()
	held, err := previews.Get(ctx, h.Project, appID, appPreview)
	if err != nil || held == nil {
		t.Fatalf("preview %v %v", held, err)
	}
	if _, err := h.SQL().Exec(`UPDATE app_previews SET status = 'BUILDING', deployed_sha = NULL WHERE id = $1`, appPreview); err != nil {
		t.Fatal(err)
	}
	row := func(id, status, commit, deploy string, created time.Duration) {
		insertFinishedAppPreviewBuild(t, h, finishedBuildRow{id: id, appID: appID, preview: appPreview, status: status, commit: commit,
			deploy: deploy, finished: time.Hour, created: created})
	}
	row("a-old", "SUCCEEDED", held.CommitSHA, "dep-a-old", -time.Minute)
	row("b", "SUCCEEDED", "another", "dep-b", -2*time.Minute)
	row("a-new", "RUNNING", held.CommitSHA, "", -3*time.Minute)
	if waitingPreviewBuildIDs(t, store, time.Now())["a-old"] {
		t.Fatal("an old build is waited on while newer builds of the preview exist")
	}
	if err := previews.MarkReady(ctx, h.Project, appPreview, held.CommitSHA, "a-old"); !errors.Is(err, apppreviews.ErrNotBuilding) {
		t.Fatalf("an old build made the preview ready: %v", err)
	}
	if err := previews.FailBuilding(ctx, h.Project, appPreview, held.CommitSHA, "a-old", "old"); !errors.Is(err, apppreviews.ErrNotBuilding) {
		t.Fatalf("an old build failed the preview: %v", err)
	}
	if err := previews.MarkReady(ctx, h.Project, appPreview, held.CommitSHA, "a-new"); err != nil {
		t.Fatalf("the newest build could not make its preview ready: %v", err)
	}
	if _, err := h.SQL().Exec(`UPDATE app_previews SET status = 'BUILDING', deployed_sha = NULL WHERE id = $1`, appPreview); err != nil {
		t.Fatal(err)
	}
	if err := previews.FailBuilding(ctx, h.Project, appPreview, held.CommitSHA, "a-new", "the new build failed"); err != nil {
		t.Fatalf("the newest build could not fail its preview: %v", err)
	}
	// A newest build that finished with no deploy is listed, to be failed, not skipped.
	row("no-deploy", "SUCCEEDED", held.CommitSHA, "", -4*time.Minute)
	if _, err := h.SQL().Exec(`UPDATE app_previews SET status = 'BUILDING' WHERE id = $1`, appPreview); err != nil {
		t.Fatal(err)
	}
	if !waitingPreviewBuildIDs(t, store, time.Now())["no-deploy"] {
		t.Fatal("a build with no deploy is skipped, so its preview stays building")
	}
}
