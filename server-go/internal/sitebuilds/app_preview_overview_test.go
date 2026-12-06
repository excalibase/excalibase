package sitebuilds

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestAppPreviewOverview_ListsThePreviewsAndTheUsageBesideTheSettings(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	previews.listed = []*apppreviews.Preview{{ID: "pv1", AppID: testApp, Number: 7, Hostname: "pv--abc.apps.test", Status: apppreviews.StatusReady}}
	previews.used, previews.max = 1, 3
	overview, err := bed.service.AppPreviewOverview(context.Background(), testProject, testApp)
	if err != nil {
		t.Fatal(err)
	}
	if overview.Mode != PreviewModePullRequests || len(overview.Previews) != 1 || overview.Previews[0].Number != 7 || overview.Used != 1 || overview.Max != 3 {
		t.Fatalf("%+v", overview)
	}
}

func TestAppPreviewOverview_WithNothingWiredIsEmptyNotAnError(t *testing.T) {
	bed := previewBed(t, features.AppGitBuilds, features.AppPreviews)
	overview, err := bed.service.AppPreviewOverview(context.Background(), testProject, testApp)
	if err != nil || len(overview.Previews) != 0 || overview.Max != 0 {
		t.Fatalf("%+v %v", overview, err)
	}
}

func TestAppPreviewOverview_IsNotAvailableWhilePreviewsAreOff(t *testing.T) {
	bed := previewBed(t, features.AppGitBuilds)
	if _, err := bed.service.AppPreviewOverview(context.Background(), testProject, testApp); !errors.Is(err, ErrAppPreviewsOff) {
		t.Fatalf("err = %v", err)
	}
}

func TestRemoveAppPreview_TakesTheNamedPreviewOfTheNamedApp(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	if err := bed.service.RemoveAppPreview(context.Background(), testProject, testApp, "pv1"); err != nil {
		t.Fatal(err)
	}
	if len(previews.removedIDs) != 1 || previews.removedIDs[0] != "pv1" {
		t.Fatalf("removed %v", previews.removedIDs)
	}
}

func TestRemoveAppPreview_RefusesWhilePreviewsAreOffAndAnUnknownApp(t *testing.T) {
	bed := previewBed(t, features.AppGitBuilds)
	if err := bed.service.RemoveAppPreview(context.Background(), testProject, testApp, "pv1"); !errors.Is(err, ErrAppPreviewsOff) {
		t.Fatalf("flag off: %v", err)
	}
	on, previews := prBed(t, PreviewModePullRequests)
	if err := on.service.RemoveAppPreview(context.Background(), testProject, "no-such-app", "pv1"); err == nil {
		t.Fatal("a preview of an app the project does not hold was removed")
	}
	if len(previews.removedIDs) != 0 {
		t.Fatalf("removed %v", previews.removedIDs)
	}
}

func TestRemoveAppPreview_WithNoPreviewServiceWiredIsOffNotAPanic(t *testing.T) {
	bed := previewBed(t, features.AppGitBuilds, features.AppPreviews)
	if err := bed.service.RemoveAppPreview(context.Background(), testProject, testApp, "pv1"); !errors.Is(err, ErrAppPreviewsOff) {
		t.Fatalf("err = %v", err)
	}
}

func TestAppPreviewOverview_AnAppWithNoPreviewsListsNoneNotNull(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	previews.listed = nil
	overview, err := bed.service.AppPreviewOverview(context.Background(), testProject, testApp)
	if err != nil || overview.Previews == nil {
		t.Fatalf("%+v %v", overview, err)
	}
}
