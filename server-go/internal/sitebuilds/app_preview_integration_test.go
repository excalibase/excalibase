//go:build integration

package sitebuilds_test

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitebuildstest"
)

// A developer's mode and an Admin's opt-in saved one after the other never undo each other.
func TestAppPreviewSettings_SaveByKeyInPostgres(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	ctx := context.Background()
	appID := h.AddApp(h.Project)
	if err := h.Store.SaveAppPreviewMode(ctx, h.Project, appID, sitebuilds.PreviewModePullRequests); !errors.Is(err, sitebuilds.ErrNotConnected) {
		t.Fatalf("an app with no repository: %v", err)
	}
	connection := &sitebuilds.AppConnection{AppID: appID, GitSource: sitebuilds.GitSource{ProjectID: h.Project, Provider: "github",
		InstallationID: 1, RepositoryID: 2, Repository: "acme/web", ConnectedBy: h.User}, Settings: sitebuilds.AppSettings{Branch: "main",
		Builder: sitebuilds.AppBuilderAuto}}
	if err := h.Store.SaveAppConnection(ctx, connection); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.SaveAppPreviewMode(ctx, h.Project, appID, sitebuilds.PreviewModePullRequests); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.SaveAppPreviewAccess(ctx, h.Project, appID, sitebuilds.PreviewAccess{PublicLinks: true}); err != nil {
		t.Fatal(err)
	}
	shared := []apphost.PreviewVariable{{Name: "LOG_LEVEL", From: apphost.PreviewFromApp}, {Name: "KEY", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret}}
	if err := h.Store.SaveAppPreviewVariables(ctx, h.Project, appID, shared); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.SaveAppPreviewMode(ctx, h.Project, appID, sitebuilds.PreviewModePullRequests); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.SaveAppPreviewMode(ctx, "proj-other", appID, sitebuilds.PreviewModeOff); !errors.Is(err, sitebuilds.ErrNotConnected) {
		t.Errorf("another project's write reached the app: %v", err)
	}
	got, err := h.Store.GetAppConnection(ctx, h.Project, appID)
	if err != nil || got.Previews.Mode != sitebuilds.PreviewModePullRequests || !got.Previews.PublicLinks || len(got.Previews.Variables) != 2 || got.Previews.Variables[1].Value != nil {
		t.Errorf("stored %+v %v", got, err)
	}
	if err := h.Store.SaveAppPreviewVariables(ctx, h.Project, appID, nil); err != nil {
		t.Fatal(err)
	}
	got, err = h.Store.GetAppConnection(ctx, h.Project, appID)
	if err != nil || len(got.Previews.Variables) != 0 || got.Previews.Mode != sitebuilds.PreviewModePullRequests || !got.Previews.PublicLinks {
		t.Errorf("clearing the variables undid the mode or access: %+v %v", got, err)
	}
	checkMigrationDownAndUp(t, h, "000152_app_previews", `SELECT COUNT(*) FROM information_schema.columns
		WHERE table_name = 'app_git_connections' AND column_name = 'preview_settings'`)
}
