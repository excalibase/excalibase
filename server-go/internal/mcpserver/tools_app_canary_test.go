package mcpserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
)

var canaryOn = []features.Feature{features.AppBlueGreen, features.AppCanary}

func routePromoteDeploy() routeCase {
	until := appNow.Add(15 * time.Minute)
	promoted := apphost.Deploy{ID: "d2", AppID: "web", ProjectID: testProjectA, Revision: 4, Image: "ghcr.io/a/web:2", Kind: "deploy", Status: "succeeded", CreatedAt: appNow,
		Spec: apphost.DeploySpec{URL: "https://web.example.test", Report: &apphost.DeployReport{Strategy: &apphost.StrategyReport{
			Kind: apphost.StrategyCanary, Phase: apphost.PhaseStandby, StandbyUntil: &until, StandbyDeployID: "d1"}}}}
	return routeCase{
		name: "promote_deploy", tool: "promote_deploy", features: canaryOn,
		args: map[string]any{"project_id": testProjectA, "app_id": "web", "deploy_id": "d2"},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodGet, projectsA+"/apps/web/", 200, `{"id":"web","name":"web","image":"ghcr.io/a/web:2","port":8080,"replicas":2,"version":9}`)
			f.on(http.MethodPost, projectsA+"/apps/web/deploys/d2/promote", 200, realJSON(promoted, plantedFields))
		},
		expect: []string{"GET " + projectsA + "/apps/web/", "POST " + projectsA + "/apps/web/deploys/d2/promote"},
		check: func(t *testing.T, calls []recordedCall, out map[string]any) {
			if calls[1].Header.Get("If-Match") != "9" {
				t.Errorf("If-Match %q: the promote is made at the version read", calls[1].Header.Get("If-Match"))
			}
			deploy, _ := out["deploy"].(map[string]any)
			if deploy["id"] != "d2" || deploy["status"] != "succeeded" || out["standbyDeployId"] != "d1" {
				t.Fatalf("out = %v", out)
			}
			for _, hidden := range []string{"plantedSecret", "nested", "spec", "createdBy"} {
				if _, ok := deploy[hidden]; ok {
					t.Errorf("deploy carries %s: %v", hidden, deploy)
				}
			}
		},
	}
}

func routeAbortDeploy() routeCase {
	aborted := apphost.Deploy{ID: "d2", AppID: "web", ProjectID: testProjectA, Revision: 4, Image: "ghcr.io/a/web:2", Kind: "deploy", Status: "aborted", CreatedAt: appNow}
	return routeCase{
		name: "abort_deploy", tool: "abort_deploy", features: canaryOn,
		args: map[string]any{"project_id": testProjectA, "app_id": "web", "deploy_id": "d2"},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodPost, projectsA+"/apps/web/deploys/d2/abort", 200, realJSON(aborted, plantedFields))
		},
		expect: []string{"POST " + projectsA + "/apps/web/deploys/d2/abort"},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			deploy, _ := out["deploy"].(map[string]any)
			if deploy["id"] != "d2" || deploy["status"] != "aborted" {
				t.Fatalf("out = %v", out)
			}
			if _, ok := deploy["plantedSecret"]; ok {
				t.Errorf("deploy carries plantedSecret: %v", deploy)
			}
		},
	}
}
