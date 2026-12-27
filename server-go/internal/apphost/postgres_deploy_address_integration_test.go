//go:build integration

package apphost_test

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestPGDeployStore_HasDeployedURL(t *testing.T) {
	ensureProjects(t, "proj_deploy_url")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	app := sampleApp("proj_deploy_url", "app_deploy_url", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	const served = "https://storefront-url.apps.example.com"
	deploy := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	deploy.Spec.URL = served
	if err := deployStore.Create(deploy); err != nil {
		t.Fatalf("create deploy: %v", err)
	}
	for _, tc := range []struct {
		app, url string
		want     bool
	}{{app.ID, served, true}, {app.ID, "https://moved.example.net", false}, {"app_other", served, false}} {
		got, err := deployStore.HasDeployedURL(app.ProjectID, tc.app, tc.url)
		if err != nil || got != tc.want {
			t.Errorf("HasDeployedURL(%s, %s) = %v, %v; want %v", tc.app, tc.url, got, err, tc.want)
		}
	}
}
