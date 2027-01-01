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
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestContainerRoutesAreMountedOnlyWithTheirFeature(t *testing.T) {
	store := fakestore.NewProjects()
	off := flaggedContainers{flags: features.NewStatic(), inner: store}
	if _, err := off.FindProject(context.Background(), "prj-aaaaaaaaaaaa"); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("off: %v, want not found", err)
	}
	on := flaggedContainers{flags: features.NewStatic(), inner: store}
	if _, err := on.FindProject(context.Background(), "prj-aaaaaaaaaaaa"); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("on, no such container: %v", err)
	}
	if got := containerAccessOptions(&handlerDeps{}); got != nil {
		t.Fatalf("no store, no option: %v", got)
	}
}

// With project containers on, the held-backups list is for an org's owners and admins: a developer is
// refused, a stranger is told the org does not exist.
func TestHeldBackupsAreMountedWithTheFlagAndForAnOrgAdminOnly(t *testing.T) {
	const orgAdminID = "u-org-admin"
	var orgAdminToken string
	router, who, _, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps, platform *fakePlatform) {
		deps.features = features.NewStatic()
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

// TestBoundTokenAddsOnlyTheFirstDatabaseOfItsOwnProject: a token bound to an empty project reaches the add handler
// (the AI Tools page gives this token), a token bound to another project does not, and an unbound session is
// unchanged.
func TestBoundTokenAddsOnlyTheFirstDatabaseOfItsOwnProject(t *testing.T) {
	const orgAdminID = "u-org-admin"
	ctx := context.Background()
	project := &domain.Project{OrgID: matrixOrgA, OwnerID: orgAdminID, Name: "Shop", Namespace: "ns", Status: domain.ProjectActive}
	var unbound, bound string
	router, who, _, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps, platform *fakePlatform) {
		deps.features = features.NewStatic()
		containers := deps.containerFinder.(*fakestore.Projects)
		if err := containers.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, project) }); err != nil {
			t.Fatal(err)
		}
		svc := service.NewProvisioningService(fakestore.NewInstances(), provisioner.NewFactory(), k8s.NewMockClient())
		svc.SetContainerStore(containers)
		deps.provHandler = handler.NewProvisioningHandler(svc, nil)
		platform.AddMember(matrixOrgA, orgAdminID, domain.OrgRoleAdmin)
		platform.Users[orgAdminID] = &domain.User{ID: orgAdminID, Role: "user", Active: true}
		issue := func(name string, token domain.AccessToken) string {
			raw := testutil.FixtureToken(name)
			token.TokenHash, token.UserID = auth.HashToken(raw), orgAdminID
			platform.ByHash[token.TokenHash] = &token
			return raw
		}
		unbound = issue("org-admin-session", domain.AccessToken{Scopes: auth.ScopeSession})
		bound = issue("org-admin-bound", domain.AccessToken{ProjectID: project.ID, Scopes: "read,write"})
	})
	add := "/api/projects/" + project.ID + "/databases"
	if code := matrixRequest(router, http.MethodPost, add, unbound); gateRefusal(code) {
		t.Fatalf("an org admin's own session: %d, want it past the gates", code)
	}
	if code := matrixRequest(router, http.MethodPost, add, bound); gateRefusal(code) {
		t.Errorf("a token bound to the empty project: %d, want it past the gates", code)
	}
	for name, c := range map[string]struct {
		token string
		want  int
	}{
		"a token bound to another project": {who[callerBoundElsewhere], http.StatusNotFound},
		"a developer of the org":           {who[callerDeveloper], http.StatusForbidden},
		"another org":                      {who[callerOtherOrg], http.StatusNotFound},
		"nobody signed in":                 {who[callerAnonymous], http.StatusUnauthorized},
	} {
		if code := matrixRequest(router, http.MethodPost, add, c.token); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}
	if code := matrixRequest(router, http.MethodPost, "/api/projects/"+matrixProjectA+"/databases", unbound); code != http.StatusConflict {
		t.Errorf("a database id on the add route: %d, want 409", code)
	}
}
