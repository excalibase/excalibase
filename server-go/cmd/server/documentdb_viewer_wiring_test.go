package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// EXC-1399: a Viewer reads which collections are live, and changes none.
func TestAViewerReadsTheLiveCollectionsAndChangesNothing(t *testing.T) {
	const viewerID = "viewer-1399"
	raw := testutil.FixtureToken("viewer-1399")
	router, _, _, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(_ *handlerDeps, p *fakePlatform) {
		p.AddMember(matrixOrgA, viewerID, domain.OrgRoleViewer)
		p.Users[viewerID] = &domain.User{ID: viewerID, Role: "user", Active: true}
		p.ByHash[auth.HashToken(raw)] = &domain.AccessToken{TokenHash: auth.HashToken(raw), UserID: viewerID, Scopes: auth.ScopeSession}
	})
	base := "/api/provision/" + matrixProjectA + "/documentdb/"
	if code := matrixRequest(router, http.MethodGet, base+"collections/", raw); gateRefusal(code) {
		t.Errorf("a Viewer cannot read what is live: %d", code)
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodPut, "collections/"}, {http.MethodPut, "collections/orders"}, {http.MethodPatch, "collections/orders"},
		{http.MethodDelete, "collections/orders"}, {http.MethodPut, "collections/orders/readers/"}, {http.MethodGet, "live-check"},
	} {
		if code := matrixRequest(router, route.method, base+route.path, raw); code != http.StatusForbidden {
			t.Errorf("%s %s as a Viewer: %d, want 403", route.method, route.path, code)
		}
	}
}
