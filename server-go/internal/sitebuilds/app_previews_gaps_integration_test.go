//go:build integration

package sitebuilds_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/gitprovider"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitebuildstest"
)

// openAPIPreview opens a pull request's preview with API access on and runs its build to the end.
func openAPIPreview(t *testing.T, apiAccess bool) (*sitebuildstest.Harness, string, string) {
	t.Helper()
	h, appID := appPreviewHarness(t, sitebuildstest.Options{})
	if _, err := h.Service.SetAppPreviewAccess(context.Background(), h.Project, appID, sitebuilds.PreviewAccess{APIAccess: apiAccess}); err != nil {
		t.Fatal(err)
	}
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(12, true, prSHA, h.SiteRepo))
	if queued, err := h.DeliverPullRequest(gitprovider.PullRequestOpened, 12, prSHA, h.SiteRepo, "d-gap-open-"+h.Project); err != nil || queued != 1 {
		t.Fatalf("opened queued %d, %v", queued, err)
	}
	h.RunUntilQuiet()
	previews := appPreviewsOf(t, h, appID)
	if len(previews) != 1 {
		t.Fatalf("previews = %+v", previews)
	}
	return h, appID, previews[0].URL()
}

func TestAppPreviewAPIAccess_OnListsTheExactOriginAndOffListsNone(t *testing.T) {
	on, _, url := openAPIPreview(t, true)
	if origins := on.CorsOrigins(on.Project); !slices.Contains(origins, url) {
		t.Fatalf("an opted-in preview %s is not on the CORS list %v", url, origins)
	}
	for _, origin := range on.CorsOrigins(on.Project) {
		if origin == "*" {
			t.Fatal("a wildcard was listed")
		}
	}
	off, _, offURL := openAPIPreview(t, false)
	if origins := off.CorsOrigins(off.Project); slices.Contains(origins, offURL) {
		t.Fatalf("a preview with no opt-in is on the CORS list %v", origins)
	}
}

func TestAppPreviewAPIAccess_SwitchingItOffTakesTheOriginAtOnceAndKeepsThePreview(t *testing.T) {
	h, appID, url := openAPIPreview(t, true)
	if _, err := h.Service.SetAppPreviewAccess(context.Background(), h.Project, appID, sitebuilds.PreviewAccess{}); err != nil {
		t.Fatal(err)
	}
	if origins := h.CorsOrigins(h.Project); slices.Contains(origins, url) {
		t.Fatalf("the origin stayed after API access was switched off: %v", origins)
	}
	if len(appPreviewsOf(t, h, appID)) != 1 {
		t.Fatal("switching API access off removed the preview")
	}
}

// The origin is released with the preview on every way a preview goes, so it can never outlive it.
func TestAppPreviewAPIAccess_TheOriginGoesWithThePreview(t *testing.T) {
	h, appID, url := openAPIPreview(t, true)
	h.GitHub.SetPullRequest(h.SiteRepo, pullRequest(12, false, prSHA, h.SiteRepo))
	if _, err := h.DeliverPullRequest(gitprovider.PullRequestClosed, 12, prSHA, h.SiteRepo, "d-gap-close-"+h.Project); err != nil {
		t.Fatal(err)
	}
	if got := appPreviewsOf(t, h, appID); len(got) != 0 {
		t.Fatalf("previews after close = %+v", got)
	}
	if origins := h.CorsOrigins(h.Project); slices.Contains(origins, url) {
		t.Fatalf("the origin outlived the preview: %v", origins)
	}
}

// Disconnecting stops what a connection made: no preview and no hidden app of one is left, and no origin.
func TestDisconnectApp_LeavesNoPreviewNoHiddenAppAndNoOrigin(t *testing.T) {
	h, appID, url := openAPIPreview(t, true)
	if err := h.Service.DisconnectApp(context.Background(), h.Project, appID); err != nil {
		t.Fatal(err)
	}
	if got := appPreviewsOf(t, h, appID); len(got) != 0 {
		t.Fatalf("previews after a disconnect = %+v", got)
	}
	if left := rowCount(t, h, `SELECT count(*) FROM apps WHERE project_id = $1 AND preview_of IS NOT NULL`, h.Project); left != 0 {
		t.Fatalf("hidden preview apps left = %d", left)
	}
	if origins := h.CorsOrigins(h.Project); slices.Contains(origins, url) {
		t.Fatalf("the origin outlived the disconnect: %v", origins)
	}
	if listed, _ := h.AppStore.List(h.Project); len(listed) != 1 {
		t.Fatalf("the app itself must stay: %d apps", len(listed))
	}
}

// Uninstalling the GitHub App drops the connections; the previews, their hidden apps and their origins go with them.
func TestUninstallingTheAppRemovesAppPreviewsAndTheirOrigins(t *testing.T) {
	h, appID, url := openAPIPreview(t, true)
	body := []byte(fmt.Sprintf(`{"action":"deleted","installation":{"id":%d}}`, h.Installation))
	header := http.Header{"X-Github-Event": {"installation"}, "X-Hub-Signature-256": {h.GitHub.Sign(body)}}
	if _, err := h.Service.HandleWebhook(context.Background(), header, body); err != nil {
		t.Fatal(err)
	}
	if got := appPreviewsOf(t, h, appID); len(got) != 0 {
		t.Fatalf("previews after the uninstall = %+v", got)
	}
	if left := rowCount(t, h, `SELECT count(*) FROM apps WHERE project_id = $1 AND preview_of IS NOT NULL`, h.Project); left != 0 {
		t.Fatalf("hidden preview apps left = %d", left)
	}
	if origins := h.CorsOrigins(h.Project); slices.Contains(origins, url) {
		t.Fatalf("the origin outlived the uninstall: %v", origins)
	}
}
