package service

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// The next deploy runs the command saved last; a roll back runs the one of its version and leaves the saved one.
func TestStartCommandOfTheNextDeployAndOfARollBack(t *testing.T) {
	app := sampleDeployApp()
	app.Args = []string{"node", "old.js"}
	svc, deploys, _ := newDeployTestService(t, app)
	first, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, first.ID, apphost.DeployStatusSucceeded)
	apps := svc.apps.(*fakeAppStoreForDeploy)
	apps.mu.Lock()
	apps.apps[app.ProjectID+"/"+app.ID].Args = []string{"node", "new.js"}
	apps.mu.Unlock()
	second, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, second.ID, apphost.DeployStatusSucceeded)
	back, err := svc.RedeployApp(context.Background(), app.ProjectID, app.ID, first.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(second.Config.Args, []string{"node", "new.js"}) || !slices.Equal(back.Config.Args, []string{"node", "old.js"}) {
		t.Errorf("next %v, roll back %v", second.Config.Args, back.Config.Args)
	}
}
