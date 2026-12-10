//go:build integration

package sitebuilds_test

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitebuildstest"
)

// EXC-660: the database setting is one key of the connection's preview settings; no other save undoes it and it undoes
// none of theirs. A connection saved before it existed reads as off.
func TestAppPreviewDatabase_SavesByKeyInPostgres(t *testing.T) {
	h := sitebuildstest.New(t, sitebuildstest.Options{AppsOn: true})
	ctx := context.Background()
	appID := h.AddApp(h.Project)
	if err := h.Store.SaveAppPreviewDatabase(ctx, h.Project, appID, true); !errors.Is(err, sitebuilds.ErrNotConnected) {
		t.Fatalf("an app with no repository: %v", err)
	}
	connection := &sitebuilds.AppConnection{AppID: appID, GitSource: sitebuilds.GitSource{ProjectID: h.Project, Provider: "github",
		InstallationID: 1, RepositoryID: 2, Repository: "acme/web", ConnectedBy: h.User}, Settings: sitebuilds.AppSettings{Branch: "main",
		Builder: sitebuilds.AppBuilderAuto}}
	if err := h.Store.SaveAppConnection(ctx, connection); err != nil {
		t.Fatal(err)
	}
	if got, err := h.Store.GetAppConnection(ctx, h.Project, appID); err != nil || got.Previews.DatabaseRead {
		t.Fatalf("a new connection reads the database: %+v %v", got, err)
	}
	if err := h.Store.SaveAppPreviewDatabase(ctx, h.Project, appID, true); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.SaveAppPreviewMode(ctx, h.Project, appID, sitebuilds.PreviewModePullRequests); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.SaveAppPreviewAccess(ctx, h.Project, appID, sitebuilds.PreviewAccess{}); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.SaveAppPreviewVariables(ctx, h.Project, appID, nil); err != nil {
		t.Fatal(err)
	}
	got, err := h.Store.GetAppConnection(ctx, h.Project, appID)
	if err != nil || !got.Previews.DatabaseRead || got.Previews.Mode != sitebuilds.PreviewModePullRequests {
		t.Fatalf("another save undid the setting, or it undid theirs: %+v %v", got, err)
	}
	if err := h.Store.SaveAppPreviewDatabase(ctx, "proj-other", appID, false); !errors.Is(err, sitebuilds.ErrNotConnected) {
		t.Errorf("another project's write reached the app: %v", err)
	}
	if err := h.Store.SaveAppPreviewDatabase(ctx, h.Project, appID, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.Store.GetAppConnection(ctx, h.Project, appID); got.Previews.DatabaseRead {
		t.Error("the setting stayed on")
	}
}
