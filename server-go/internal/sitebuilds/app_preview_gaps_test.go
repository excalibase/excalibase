package sitebuilds

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
)

func buildOf(preview *PreviewBuild) *Build {
	return &Build{ID: "b1", ProjectID: testProject, AppID: testApp, PreviewID: "pv9", Preview: preview, Kind: KindApp}
}

func setAPIAccess(t *testing.T, bed *testBed, on bool) {
	t.Helper()
	if err := bed.store.SaveAppPreviewAccess(context.Background(), testProject, testApp, PreviewAccess{APIAccess: on}); err != nil {
		t.Fatal(err)
	}
}

// What the connection says now decides, not the snapshot the build was queued with: an Admin who switched the option off
// after the build was queued must not see the deploy take it.
func TestGrantAppPreviewAccess_FollowsTheConnectionNotTheBuildSnapshot(t *testing.T) {
	for name, tc := range map[string]struct {
		now      bool
		snapshot *PreviewBuild
		want     bool
	}{
		"off now, stale on":   {false, &PreviewBuild{APIAccess: true}, false},
		"on now":              {true, &PreviewBuild{APIAccess: false}, true},
		"on now, a fork":      {true, &PreviewBuild{FromFork: true}, false},
		"on now, no snapshot": {true, nil, false},
	} {
		bed, previews := prBed(t, PreviewModePullRequests)
		setAPIAccess(t, bed, tc.now)
		if err := bed.service.grantAppPreviewAccess(context.Background(), buildOf(tc.snapshot)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(previews.allowCalls) == 0 || previews.allowCalls[0] != tc.want {
			t.Errorf("%s: allow calls %v, want first %v", name, previews.allowCalls, tc.want)
		}
	}
}

func TestGrantAppPreviewAccess_ADisconnectedAppGrantsNothing(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	setAPIAccess(t, bed, true)
	delete(bed.store.appConnections, Target{Kind: KindApp, ProjectID: testProject, ID: testApp})
	if err := bed.service.grantAppPreviewAccess(context.Background(), buildOf(&PreviewBuild{APIAccess: true})); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(previews.allowCalls, true) {
		t.Fatalf("a disconnected app's preview was granted: %v", previews.allowCalls)
	}
}

// The option can go off between the read and the add; the grant is read again after the add and taken back.
func TestGrantAppPreviewAccess_AnOptionSwitchedOffDuringTheAddTakesTheGrantBack(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	setAPIAccess(t, bed, true)
	previews.onAllow = func(allow bool) {
		if allow {
			setAPIAccess(t, bed, false)
		}
	}
	if err := bed.service.grantAppPreviewAccess(context.Background(), buildOf(&PreviewBuild{APIAccess: true})); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(previews.allowCalls, []bool{true, false}) {
		t.Fatalf("allow calls %v, want the grant and then its release", previews.allowCalls)
	}
}

// A grant that did not happen says so on the commit, by its class and not by the store's own words.
func TestPreviewBuild_AFailedGrantIsSaidOnTheCommitStatus(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	setAPIAccess(t, bed, true)
	previews.allowErr = errors.New("pq: connection refused at 10.0.0.7")
	openedBuild(t, bed, 50)
	bed.runAll()
	statuses := bed.provider.postedStatuses()
	if len(statuses) != 1 || statuses[0].State != gitprovider.StatusSuccess {
		t.Fatalf("statuses = %+v", statuses)
	}
	if !strings.Contains(statuses[0].Description, "API access was not applied") || strings.Contains(statuses[0].Description, "10.0.0.7") {
		t.Fatalf("description %q", statuses[0].Description)
	}
}

func TestPreviewBuild_ASuccessfulGrantAddsNothingToTheStatus(t *testing.T) {
	bed, _ := prBed(t, PreviewModePullRequests)
	setAPIAccess(t, bed, true)
	openedBuild(t, bed, 51)
	bed.runAll()
	if got := bed.provider.postedStatuses()[0].Description; got != "Preview deployed" {
		t.Fatalf("description %q", got)
	}
}

// Both passes of a disconnect run: the second takes a preview that a pull request event opened while the first ran.
func TestDisconnectApp_RunsTheRemovalAgainAfterTheConnectionIsGone(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	if err := bed.service.DisconnectApp(context.Background(), testProject, testApp); err != nil {
		t.Fatal(err)
	}
	if len(previews.removedAll) != 2 {
		t.Fatalf("removal ran %d times, want before and after the connection goes", len(previews.removedAll))
	}
}

func TestDisconnectApp_ALateFailureIsTold(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	previews.failRemoveAllOn = 2
	if err := bed.service.DisconnectApp(context.Background(), testProject, testApp); err == nil {
		t.Fatal("a preview that stayed after the disconnect reported success")
	}
}

// Uninstalling the GitHub App, or taking the repository off it, drops the connections: their previews go too.
func TestUninstall_RemovesTheAppsPreviews(t *testing.T) {
	for name, event := range map[string]gitprovider.Event{
		"uninstall":       {DeliveryID: "d-un", RemovedInstallation: testInstall},
		"repository gone": {DeliveryID: "d-rm", RemovedFrom: testInstall, RemovedRepositories: []int64{testRepoID}},
	} {
		bed, previews := prBed(t, PreviewModePullRequests)
		bed.provider.event = event
		bed.deliver(t)
		if !slices.Contains(previews.removedAll, testApp) {
			t.Errorf("%s: previews removed for %v", name, previews.removedAll)
		}
		if conn, _ := bed.store.GetAppConnection(context.Background(), testProject, testApp); conn != nil {
			t.Errorf("%s: the connection stayed", name)
		}
	}
}

func TestUninstall_APreviewThatCannotGoDoesNotKeepTheConnection(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	previews.removeErr = errors.New("cluster unreachable")
	bed.provider.event = gitprovider.Event{DeliveryID: "d-un2", RemovedInstallation: testInstall}
	bed.deliver(t)
	if conn, _ := bed.store.GetAppConnection(context.Background(), testProject, testApp); conn != nil {
		t.Fatal("the connection stayed: the sweep takes the REMOVING rows")
	}
}

// A build refused because the app was disconnected is not a failed preview but a preview with no app to serve: it goes.
func TestPreviewBuild_ARefusalForADisconnectedAppRemovesThePreview(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	openedBuild(t, bed, 52)
	delete(bed.store.appConnections, Target{Kind: KindApp, ProjectID: testProject, ID: testApp})
	bed.runAll()
	if !slices.Contains(previews.removedAll, testApp) {
		t.Fatalf("the preview of a disconnected app stayed: %v", previews.removedAll)
	}
}

func TestPreviewBuild_AnOrdinaryFailureStillOnlyFailsThePreview(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.publisher.err = errors.New("push failed")
	openedBuild(t, bed, 53)
	bed.runAll()
	if len(previews.removedAll) != 0 || previews.failed["pv-id-1"] == "" {
		t.Fatalf("removed %v failed %v", previews.removedAll, previews.failed)
	}
}

// A grant refused because the preview is already going is not a failure of the API access setting: the commit says nothing of it.
func TestPreviewBuild_AGrantRefusedForAPreviewBeingRemovedAddsNoNoteToTheStatus(t *testing.T) {
	for name, refusal := range map[string]error{"removing": apppreviews.ErrRemoving, "gone": apppreviews.ErrNotFound} {
		bed, previews := prBed(t, PreviewModePullRequests)
		setAPIAccess(t, bed, true)
		previews.allowErr = refusal
		openedBuild(t, bed, 60)
		bed.runAll()
		if got := bed.provider.postedStatuses()[0].Description; got != "Preview deployed" {
			t.Errorf("%s: description %q", name, got)
		}
	}
}
