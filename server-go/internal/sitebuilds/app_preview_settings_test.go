package sitebuilds

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sites"
)

// previewBed is a bed whose app previews flag is on, with an app connected.
func previewBed(t *testing.T, on ...features.Feature) *testBed {
	t.Helper()
	bed := newTestBed(true)
	bed.service.EnableApps(AppSupport{Apps: fakeApps{}, Limits: fakeLimits{}, Files: bed.provider, Flags: features.NewStatic(on...)})
	bed.connectApp(AppSettings{})
	return bed
}

func TestAppPreviewAllowed_NeverForAFork(t *testing.T) {
	for _, forks := range []bool{false, true} {
		settings := PreviewSettings{Mode: PreviewModePullRequests, PreviewAccess: PreviewAccess{Forks: forks}}
		if appPreviewAllowed(settings, sites.PreviewSourcePullRequest, true) {
			t.Errorf("a fork pull request is previewed with forks=%v", forks)
		}
		if !appPreviewAllowed(settings, sites.PreviewSourcePullRequest, false) {
			t.Errorf("a same-repository pull request is not previewed with forks=%v", forks)
		}
	}
	if appPreviewAllowed(PreviewSettings{Mode: PreviewModeOff}, sites.PreviewSourcePullRequest, false) {
		t.Error("previews are off, yet a pull request is allowed")
	}
	if appPreviewAllowed(PreviewSettings{Mode: PreviewModePullRequests}, sites.PreviewSourceBranch, false) {
		t.Error("pull-requests mode allows a branch")
	}
}

func TestAppPreviewSettings_StartOffAndSaveByKey(t *testing.T) {
	bed := previewBed(t, features.AppGitBuilds, features.AppPreviews)
	ctx := context.Background()
	got, err := bed.service.AppPreviewSettings(ctx, testProject, testApp)
	if err != nil || got.Mode != PreviewModeOff {
		t.Fatalf("a new connection: %+v %v", got, err)
	}
	if _, err := bed.service.SetAppPreviewMode(ctx, testProject, testApp, PreviewModePullRequests); err != nil {
		t.Fatal(err)
	}
	if _, err := bed.service.SetAppPreviewAccess(ctx, testProject, testApp, PreviewAccess{PublicLinks: true}); err != nil {
		t.Fatal(err)
	}
	got, err = bed.service.AppPreviewSettings(ctx, testProject, testApp)
	if err != nil || got.Mode != PreviewModePullRequests || !got.PublicLinks {
		t.Errorf("the mode and the opt-in must both stay: %+v %v", got, err)
	}
}

func TestSetAppPreviewMode_RefusesWhatIsNotAMode(t *testing.T) {
	bed := previewBed(t, features.AppGitBuilds, features.AppPreviews)
	var input *InputError
	if _, err := bed.service.SetAppPreviewMode(context.Background(), testProject, testApp, "everything"); !errors.As(err, &input) {
		t.Errorf("err = %v, want an InputError", err)
	}
}

func TestSetAppPreviewAccess_RefusesForksAndAnAppOfAnotherProject(t *testing.T) {
	bed := previewBed(t, features.AppGitBuilds, features.AppPreviews)
	ctx := context.Background()
	var input *InputError
	if _, err := bed.service.SetAppPreviewAccess(ctx, testProject, testApp, PreviewAccess{Forks: true}); !errors.As(err, &input) {
		t.Errorf("forks for an app: err = %v, want an InputError", err)
	}
	if _, err := bed.service.SetAppPreviewMode(ctx, "proj-b", testApp, PreviewModePullRequests); !errors.Is(err, apphost.ErrAppNotFound) {
		t.Errorf("another project's app: err = %v", err)
	}
	empty := newTestBed(true)
	empty.service.EnableApps(AppSupport{Apps: fakeApps{}, Limits: fakeLimits{}, Files: empty.provider,
		Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	if _, err := empty.service.SetAppPreviewMode(ctx, testProject, testApp, PreviewModePullRequests); !errors.Is(err, ErrNotConnected) {
		t.Errorf("an app with no repository: err = %v", err)
	}
}

func TestAppPreviews_FlagOffAnswersUnavailable(t *testing.T) {
	bed := previewBed(t, features.AppGitBuilds)
	ctx := context.Background()
	if _, err := bed.service.AppPreviewSettings(ctx, testProject, testApp); !errors.Is(err, ErrAppPreviewsOff) {
		t.Errorf("read: err = %v", err)
	}
	if _, err := bed.service.SetAppPreviewMode(ctx, testProject, testApp, PreviewModePullRequests); !errors.Is(err, ErrAppPreviewsOff) {
		t.Errorf("mode: err = %v", err)
	}
	if _, err := bed.service.SetAppPreviewAccess(ctx, testProject, testApp, PreviewAccess{}); !errors.Is(err, ErrAppPreviewsOff) {
		t.Errorf("access: err = %v", err)
	}
}
