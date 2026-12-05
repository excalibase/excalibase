package main

import (
	"context"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/config"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestAnExistingContainerIsFoundOnlyWithTheFeatureOn(t *testing.T) {
	ctx := context.Background()
	store := fakestore.NewProjects()
	project := &domain.Project{OrgID: "org-1", OwnerID: "u-1", Name: "Shop", Namespace: "ns", Status: domain.ProjectActive}
	if err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, project) }); err != nil {
		t.Fatal(err)
	}
	off := flaggedContainers{flags: features.NewStatic(), inner: store}
	if _, err := off.FindProject(ctx, project.ID); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("off, a real container: %v, want not found", err)
	}
	on := flaggedContainers{flags: features.NewStatic(features.ProjectContainers), inner: store}
	if found, err := on.FindProject(ctx, project.ID); err != nil || found.ID != project.ID {
		t.Fatalf("on, the same container: %v %v", found, err)
	}
}

func TestContainerRoutesAreMountedOnlyWithTheirFeature(t *testing.T) {
	store := fakestore.NewProjects()
	off := flaggedContainers{flags: features.NewStatic(), inner: store}
	if _, err := off.FindProject(context.Background(), "prj-aaaaaaaaaaaa"); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("off: %v, want not found", err)
	}
	on := flaggedContainers{flags: features.NewStatic(features.ProjectContainers), inner: store}
	if _, err := on.FindProject(context.Background(), "prj-aaaaaaaaaaaa"); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("on, no such container: %v", err)
	}
	if got := containerAccessOptions(&handlerDeps{}); got != nil {
		t.Fatalf("no store, no option: %v", got)
	}
}

func TestContainerApiAnswersAsUnmountedWhileOff(t *testing.T) {
	router, who, _ := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps) {
		deps.features = features.NewStatic()
	})
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/api/projects"},
		{http.MethodPost, "/api/projects"},
		{http.MethodGet, "/api/projects/" + matrixProjectA + "/services"},
		{http.MethodDelete, "/api/projects/" + matrixProjectA},
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/retained-backups"},
		{http.MethodGet, "/api/orgs/" + matrixOrgA + "/retained-backups/bk-1"},
	} {
		if code := matrixRequest(router, call.method, call.path, who[callerDeveloper]); code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404 while the feature is off", call.method, call.path, code)
		}
	}
}

// With project containers on, the held-backups list is for an org's owners and admins: a developer is
// refused, a stranger is told the org does not exist.
func TestHeldBackupsAreMountedWithTheFlagAndForAnOrgAdminOnly(t *testing.T) {
	const orgAdminID = "u-org-admin"
	var orgAdminToken string
	router, who, _, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps, platform *fakePlatform) {
		deps.features = features.NewStatic(features.ProjectContainers)
		platform.AddMember(matrixOrgA, orgAdminID, domain.OrgRoleAdmin)
		platform.Users[orgAdminID] = &domain.User{ID: orgAdminID, Role: "user", Active: true}
		orgAdminToken = testutil.FixtureToken("org-admin")
		hash := auth.HashToken(orgAdminToken)
		platform.ByHash[hash] = &domain.AccessToken{TokenHash: hash, UserID: orgAdminID, Scopes: auth.ScopeSession}
	})
	list := "/api/orgs/" + matrixOrgA + "/retained-backups"
	for name, c := range map[string]struct {
		token string
		want  int
	}{
		"an org admin":     {orgAdminToken, http.StatusOK},
		"a developer":      {who[callerDeveloper], http.StatusForbidden},
		"another org":      {who[callerOtherOrg], http.StatusNotFound},
		"nobody signed in": {who[callerAnonymous], http.StatusUnauthorized},
	} {
		if code := matrixRequest(router, http.MethodGet, list, c.token); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}
}
