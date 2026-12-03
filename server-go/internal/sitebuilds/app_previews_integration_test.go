//go:build integration

package sitebuilds_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitebuildstest"
)

// appPreviewHarness connects an app to the harness repository, runs its first build and sets pull request previews.
func appPreviewHarness(t *testing.T, options sitebuildstest.Options) (*sitebuildstest.Harness, string) {
	t.Helper()
	options.AppsOn, options.AppPreviews = true, true
	h := sitebuildstest.New(t, options)
	appID := h.AddApp(h.Project)
	h.ConnectApp(appID, sitebuilds.AppSettings{Branch: "main", Builder: sitebuilds.AppBuilderDockerfile})
	if _, err := h.Service.SetAppPreviewMode(context.Background(), h.Project, appID, sitebuilds.PreviewModePullRequests); err != nil {
		t.Fatalf("set the app's preview mode: %v", err)
	}
	return h, appID
}

func appPreviewsOf(t *testing.T, h *sitebuildstest.Harness, appID string) []*apppreviews.Preview {
	t.Helper()
	found, err := apppreviews.NewPostgresStore(h.SQL()).List(context.Background(), h.Project, appID)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestAppPullRequestPreviewIsRebuiltOnPushAndRemovedOnClose(t *testing.T) {
	h, appID := appPreviewHarness(t, sitebuildstest.Options{})
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(12, true, prSHA, h.SiteRepo))
	if queued, err := h.DeliverPullRequest(gitprovider.PullRequestOpened, 12, prSHA, h.SiteRepo, "d-app-pr-1"); err != nil || queued != 1 {
		t.Fatalf("opened queued %d, %v", queued, err)
	}
	h.RunUntilQuiet()
	first := appPreviewsOf(t, h, appID)
	if len(first) != 1 || first[0].Number != 12 || first[0].Status != apppreviews.StatusReady || first[0].DeployedSHA != prSHA {
		t.Fatalf("preview = %+v", first)
	}
	// The app's own build and the preview's run side by side, so they are told apart by the preview, not by order.
	forPreview := publishedForPreview(h, first[0].ID)
	if len(forPreview) != 1 || forPreview[0].AppID != appID {
		t.Fatalf("published for the preview = %+v", forPreview)
	}

	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(12, true, prNewSHA, h.SiteRepo))
	if _, err := h.DeliverPullRequest(gitprovider.PullRequestSynchronize, 12, prNewSHA, h.SiteRepo, "d-app-pr-2"); err != nil {
		t.Fatal(err)
	}
	h.RunUntilQuiet()
	second := appPreviewsOf(t, h, appID)
	if len(second) != 1 || second[0].ID != first[0].ID || second[0].Hostname != first[0].Hostname || second[0].DeployedSHA != prNewSHA {
		t.Fatalf("after a push the preview is %+v, was %+v", second, first)
	}
	if listed, _ := h.AppStore.List(h.Project); len(listed) < 1 {
		t.Fatal("the project lost its app")
	}

	assertCloseRemovesOnlyAClosedPullRequestsPreview(t, h, appID, first[0].ID)
}

func assertCloseRemovesOnlyAClosedPullRequestsPreview(t *testing.T, h *sitebuildstest.Harness, appID, previewID string) {
	t.Helper()
	if _, err := h.DeliverPullRequest(gitprovider.PullRequestClosed, 12, prNewSHA, h.SiteRepo, "d-app-pr-3"); err != nil {
		t.Fatal(err)
	}
	if len(appPreviewsOf(t, h, appID)) != 1 {
		t.Fatal("a close event for a pull request still open removed its preview")
	}
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(12, false, prNewSHA, h.SiteRepo))
	if _, err := h.DeliverPullRequest(gitprovider.PullRequestClosed, 12, prNewSHA, h.SiteRepo, "d-app-pr-4"); err != nil {
		t.Fatal(err)
	}
	if got := appPreviewsOf(t, h, appID); len(got) != 0 {
		t.Fatalf("previews after close = %+v", got)
	}
	if left := rowCount(t, h, `SELECT count(*) FROM apps WHERE project_id = $1 AND preview_of IS NOT NULL`, h.Project); left != 0 {
		t.Fatalf("preview apps left = %d", left)
	}
	if builds := rowCount(t, h, `SELECT count(*) FROM site_builds WHERE project_id = $1 AND preview_id = $2`, h.Project, previewID); builds != 0 {
		t.Fatalf("builds of the removed preview left = %d", builds)
	}
}

func publishedForPreview(h *sitebuildstest.Harness, previewID string) []sitebuilds.AppPublish {
	var found []sitebuilds.AppPublish
	for _, publish := range h.AppPublisher.Published() {
		if publish.PreviewID == previewID {
			found = append(found, publish)
		}
	}
	return found
}

func rowCount(t *testing.T, h *sitebuildstest.Harness, query string, args ...any) int {
	t.Helper()
	var n int
	if err := h.SQL().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An app builds one thing at a time, its previews included, so a preview waits for the app's own build and still runs after it.
func TestAppPreviewBuildRunsAfterTheAppsOwnBuild(t *testing.T) {
	h, appID := appPreviewHarness(t, sitebuildstest.Options{})
	if _, err := h.Service.RebuildApp(context.Background(), h.Project, appID, h.User); err != nil {
		t.Fatal(err)
	}
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(3, true, prSHA, h.SiteRepo))
	if _, err := h.DeliverPullRequest(gitprovider.PullRequestOpened, 3, prSHA, h.SiteRepo, "d-app-beside"); err != nil {
		t.Fatal(err)
	}
	h.Dispatcher.Tick(context.Background())
	h.Dispatcher.Wait()
	h.RunUntilQuiet()
	if got := len(h.AppRunner.Runs()); got != 2 {
		t.Fatalf("%d app builds ran, want the app's own and then the preview's", got)
	}
}

func TestAppForkPullRequestGetsNoPreview(t *testing.T) {
	h, appID := appPreviewHarness(t, sitebuildstest.Options{})
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(21, true, prSHA, forkRepo))
	if queued, err := h.DeliverPullRequest(gitprovider.PullRequestOpened, 21, prSHA, forkRepo, "d-app-fork"); err != nil || queued != 0 {
		t.Fatalf("a fork pull request queued %d, %v", queued, err)
	}
	if len(appPreviewsOf(t, h, appID)) != 0 {
		t.Fatal("a fork pull request has a preview")
	}
}

func TestAppPreviewsStopAtThePlansCapAndShowWhy(t *testing.T) {
	h, appID := appPreviewHarness(t, sitebuildstest.Options{MaxAppPreviews: 1})
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(1, true, prSHA, h.SiteRepo))
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(2, true, prSHA, h.SiteRepo))
	if queued, _ := h.DeliverPullRequest(gitprovider.PullRequestOpened, 1, prSHA, h.SiteRepo, "d-appcap-1"); queued != 1 {
		t.Fatalf("first queued %d", queued)
	}
	if queued, _ := h.DeliverPullRequest(gitprovider.PullRequestOpened, 2, prSHA, h.SiteRepo, "d-appcap-2"); queued != 0 {
		t.Fatalf("a second preview past the plan's cap queued %d", queued)
	}
	if len(appPreviewsOf(t, h, appID)) != 1 {
		t.Fatal("the cap did not hold")
	}
	builds, err := h.Service.ListAppBuilds(context.Background(), h.Project, appID)
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for _, build := range builds {
		if build.Status == sitebuilds.StatusFailed && build.FailureKind == sitebuilds.FailPreviewLimit {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("%d builds record the refusal, want 1", failed)
	}
}

// A suspension is the platform's own refusal: the commit says no more than any failed preview, the build
// record keeps the real reason, and the refused preview reads FAILED, not BUILDING for ever.
func TestAppPreviewOfASuspendedOrgPostsNoSuspensionMessageAndReadsFailed(t *testing.T) {
	var suspended atomic.Bool
	suspended.Store(true)
	h, appID := appPreviewHarness(t, sitebuildstest.Options{OwnerSuspended: &suspended})
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(15, true, prSHA, h.SiteRepo))
	if _, err := h.DeliverPullRequest(gitprovider.PullRequestOpened, 15, prSHA, h.SiteRepo, "d-app-susp"); err != nil {
		t.Fatal(err)
	}
	h.RunUntilQuiet()
	statuses := h.GitHub.Statuses(prSHA)
	if len(statuses) != 1 || statuses[0].State != gitprovider.StatusFailure || strings.Contains(strings.ToLower(statuses[0].Description), "suspend") {
		t.Fatalf("statuses = %+v", statuses)
	}
	builds, err := h.Service.ListAppBuilds(context.Background(), h.Project, appID)
	if err != nil {
		t.Fatal(err)
	}
	reasons := ""
	for _, build := range builds {
		if build.PreviewID != "" {
			reasons += build.FailureReason
		}
	}
	if reasons != orgguard.Message {
		t.Fatalf("the build record keeps %q, want the real reason for Studio", reasons)
	}
	held := appPreviewsOf(t, h, appID)
	if len(held) != 1 || held[0].Status != apppreviews.StatusFailed {
		t.Fatalf("a refused preview must read FAILED and not hold a slot as BUILDING: %+v", held)
	}
}
