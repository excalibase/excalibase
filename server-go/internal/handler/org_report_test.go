package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/orgreport"
)

// A route whose org is in the body tells the shadow check which org it checked the caller against.
func TestCreatingAProjectReportsTheOrgItChecked(t *testing.T) {
	for _, role := range []string{domain.OrgRoleAdmin, domain.OrgRoleViewer} {
		f := newContainerFixture(t, role, 0)
		ctx, report := orgreport.With(httptest.NewRequest(http.MethodPost, "/api/projects", nil).Context())
		req := httptest.NewRequest(http.MethodPost, "/api/projects", strings.NewReader(containerCreate)).WithContext(ctx)
		req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: containerUser, Role: "user"}))
		f.router.ServeHTTP(httptest.NewRecorder(), req)
		if report.Org() != containerOrg {
			t.Errorf("as %s: reported %q, want %q", role, report.Org(), containerOrg)
		}
	}
}

func TestACreateThatNeverReachedTheOrgCheckReportsNothing(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleAdmin, 0)
	ctx, report := orgreport.With(httptest.NewRequest(http.MethodPost, "/api/projects", nil).Context())
	req := httptest.NewRequest(http.MethodPost, "/api/projects", strings.NewReader(`{"orgId":"org-1"}`)).WithContext(ctx)
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: containerUser, Role: "user"}))
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || report.Org() != "" {
		t.Errorf("status %d, reported %q", rec.Code, report.Org())
	}
}

func TestProvisioningReportsTheOrgItChecked(t *testing.T) {
	r, _ := setupTestRouter(t)
	body := `{"projectName":"test","orgId":"org","databaseType":"POSTGRESQL","postgresVersion":"17"}`
	ctx, report := orgreport.With(httptest.NewRequest("POST", testProvisionPrefix, nil).Context())
	req := httptest.NewRequest("POST", testProvisionPrefix, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "member", Role: "user", Active: true}))
	r.ServeHTTP(httptest.NewRecorder(), req)
	if report.Org() != "org" {
		t.Errorf("reported %q", report.Org())
	}
}
