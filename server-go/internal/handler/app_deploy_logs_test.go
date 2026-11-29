package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/go-chi/chi/v5"
)

func deployWithLogs() *apphost.Deploy {
	code := 1
	return &apphost.Deploy{ID: "dep-1", Revision: 1, Status: apphost.DeployStatusFailed, Spec: apphost.DeploySpec{Report: &apphost.DeployReport{
		Stage: apphost.StageRollout, LogTail: "web-1: connection refused to db",
		PreDeploy: &apphost.PreDeployRun{Status: apphost.PreDeployFailed, ExitCode: &code, Output: "migration 7 failed"},
		Rollback:  &apphost.RollbackReport{Outcome: apphost.RollbackPreviousKept, Detail: "kept"},
	}}}
}

func routerAsRole(t *testing.T, deployer *fakeAppDeployer, role string) chi.Router {
	t.Helper()
	h := NewAppDeployHandler(deployer)
	h.SetFeatures(features.NewStatic(features.All()...))
	r := chi.NewRouter()
	r.Use(callerWithProjectRole(role))
	r.Route("/api/projects/{projectId}/apps/{appId}", func(r chi.Router) {
		r.Get("/deploys", h.ListDeploys)
		r.Get("/deploys/{deployId}", h.GetDeploy)
	})
	return r
}

func TestDeployReadsKeepWhatTheAppPrintedFromViewers(t *testing.T) {
	paths := []string{"/deploys", "/deploys/dep-1"}
	for _, role := range []string{domain.OrgRoleViewer, ""} {
		for _, path := range paths {
			deployer := newFakeAppDeployer()
			deployer.listDeploys = []*apphost.Deploy{deployWithLogs()}
			deployer.getDeploy[deployHandlerProject+"/app-1/dep-1"] = deployWithLogs()
			rec := doDeployRequest(t, routerAsRole(t, deployer, role), http.MethodGet, "/api/projects/"+deployHandlerProject+"/apps/app-1"+path)
			body := rec.Body.String()
			if rec.Code != http.StatusOK {
				t.Fatalf("role %q %s: %d %s", role, path, rec.Code, body)
			}
			if strings.Contains(body, "connection refused") || strings.Contains(body, "migration 7 failed") {
				t.Errorf("role %q %s: the app's log reached a caller below developer: %s", role, path, body)
			}
			if !strings.Contains(body, "previous-kept") || !strings.Contains(body, `"stage":"rollout"`) {
				t.Errorf("role %q %s: the verdict must stay: %s", role, path, body)
			}
		}
	}
}

func TestDeployReadsShowDevelopersTheLogs(t *testing.T) {
	deployer := newFakeAppDeployer()
	deployer.listDeploys = []*apphost.Deploy{deployWithLogs()}
	deployer.getDeploy[deployHandlerProject+"/app-1/dep-1"] = deployWithLogs()
	for _, path := range []string{"/deploys", "/deploys/dep-1"} {
		rec := doDeployRequest(t, routerAsRole(t, deployer, domain.OrgRoleDeveloper), http.MethodGet, "/api/projects/"+deployHandlerProject+"/apps/app-1"+path)
		if !strings.Contains(rec.Body.String(), "connection refused") || !strings.Contains(rec.Body.String(), "migration 7 failed") {
			t.Errorf("%s: a developer must see the logs: %s", path, rec.Body.String())
		}
	}
}
