package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-660: a preview runs at the smallest size however big the plan is; a deploy never grows it.
func TestDeployApp_APreviewAppStaysAtTheSmallestTier(t *testing.T) {
	svc, deployStore, _, _, app := envDeployFixture(t)
	app.PreviewOf, app.Name = "app-parent", "pv-vmkgcrkkpau5voirbieow2ddny"
	svc.SetPlanTiers(fixedPlan{tier: domain.Enterprise})
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	waitForDeployStatus(t, deployStore, deploy.ID, apphost.DeployStatusSucceeded)
	if got := deployedTier(t, deployStore, app, deploy.ID); got != domain.Free {
		t.Fatalf("a preview deployed at %s on an Enterprise plan, want FREE", got)
	}
}

func TestDeployApp_AnOrdinaryAppFollowsThePlan(t *testing.T) {
	svc, deployStore, _, _, app := envDeployFixture(t)
	svc.SetPlanTiers(fixedPlan{tier: domain.Standard})
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	waitForDeployStatus(t, deployStore, deploy.ID, apphost.DeployStatusSucceeded)
	if got := deployedTier(t, deployStore, app, deploy.ID); got != domain.Standard {
		t.Fatalf("an ordinary app deployed at %s, want STANDARD", got)
	}
}

func deployedTier(t *testing.T, store *fakeDeployStore, app *apphost.App, id string) domain.TierType {
	t.Helper()
	deploy, err := store.Get(app.ProjectID, app.ID, id)
	if err != nil || deploy == nil {
		t.Fatalf("deploy %s: %v", id, err)
	}
	return deploy.Config.Tier
}

// A preview is one replica whatever its parent asked for or the plan allows.
func TestDeployApp_APreviewAppCannotAskForMoreThanTheSmallestTiersReplicas(t *testing.T) {
	svc, _, _, _, app := envDeployFixture(t)
	app.PreviewOf, app.Name = "app-parent", "pv-vmkgcrkkpau5voirbieow2ddny"
	svc.SetPlanTiers(fixedPlan{tier: domain.Enterprise})
	free, err := config.GetAppTierConfig(domain.Free)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.appTier(context.Background(), app, free.MaxReplicas+1); err == nil {
		t.Fatalf("a preview app was allowed %d replicas on an Enterprise plan", free.MaxReplicas+1)
	}
	if _, _, err := svc.appTier(context.Background(), app, free.MaxReplicas); err != nil {
		t.Fatalf("the smallest tier's own replicas were refused: %v", err)
	}
}
