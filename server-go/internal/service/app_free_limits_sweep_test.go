package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// switchPlan is an organisation whose plan the test changes.
type switchPlan struct{ tier domain.TierType }

func (p *switchPlan) ProjectPlanTier(context.Context, string) (domain.TierType, error) {
	return p.tier, nil
}

// runningOn deploys the app under a plan with the flag as given, and marks it running.
func runningOn(t *testing.T, tier domain.TierType, flagOn bool) (*AppDeployService, *switchPlan, *k8s.MockClient, *apphost.App) {
	t.Helper()
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	plan := &switchPlan{tier: tier}
	svc.SetPlanTiers(plan)
	svc.SetFreeLimits(limitsFor(plan, flagOn))
	deploy, err := svc.DeployAppAs(context.Background(), app.ProjectID, app.ID, apphost.DeployOrigin{Actor: "dev"})
	if err != nil || deploys.getByID(deploy.ID).Status != apphost.DeployStatusSucceeded {
		t.Fatalf("deploy: %v %+v", err, deploys.getByID(deploy.ID))
	}
	stored, _ := svc.apps.Get(app.ProjectID, app.ID)
	stored.Status = apphost.StatusRunning
	setStoredApp(svc, stored)
	return svc, plan, kube, app
}

func appliedLimits(kube *k8s.MockClient, app *apphost.App) (int64, bool) {
	workload := kube.AppWorkloads[testDeployNamespace+"/"+k8s.AppObjectName(app.Name)]
	return workload.Limits.EgressBitsPerSecond, workload.Limits.DenyWebSocket
}

func deployCount(svc *AppDeployService, app *apphost.App) int {
	all, _ := svc.deploys.ListByApp(app.ProjectID, app.ID, 50)
	return len(all)
}

func TestAPlanUpgradeLiftsTheCapOfARunningApp(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	if bps, deny := appliedLimits(kube, app); bps != 1_000_000 || !deny {
		t.Fatalf("a Free app starts capped: %d %v", bps, deny)
	}
	plan.tier = domain.Standard
	svc.EnforceFreeLimits(context.Background())
	if bps, deny := appliedLimits(kube, app); bps != 0 || deny {
		t.Errorf("an upgrade must lift the cap at once: %d %v", bps, deny)
	}
}

func TestAPlanDowngradeCapsARunningApp(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Standard, true)
	if bps, _ := appliedLimits(kube, app); bps != 0 {
		t.Fatalf("a Standard app starts uncapped: %d", bps)
	}
	plan.tier = domain.Free
	svc.EnforceFreeLimits(context.Background())
	if bps, deny := appliedLimits(kube, app); bps != 1_000_000 || !deny {
		t.Errorf("a downgrade must cap at once: %d %v", bps, deny)
	}
}

func TestTurningTheFlagOnCapsAppsAlreadyRunning(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, false)
	if bps, _ := appliedLimits(kube, app); bps != 0 {
		t.Fatalf("with the flag off nothing is capped: %d", bps)
	}
	svc.SetFreeLimits(limitsFor(plan, true))
	svc.EnforceFreeLimits(context.Background())
	if bps, deny := appliedLimits(kube, app); bps != 1_000_000 || !deny {
		t.Errorf("an app running when the flag is turned on must be capped: %d %v", bps, deny)
	}
}

func TestTurningTheFlagOffLiftsTheCapOfAppsRunning(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	svc.SetFreeLimits(limitsFor(plan, false))
	svc.EnforceFreeLimits(context.Background())
	if bps, _ := appliedLimits(kube, app); bps != 0 {
		t.Errorf("flag off, no cap: %d", bps)
	}
}

func TestAnAppAlreadyAtItsPlansLimitsIsNotRedeployed(t *testing.T) {
	svc, _, _, app := runningOn(t, domain.Free, true)
	before := deployCount(svc, app)
	svc.EnforceFreeLimits(context.Background())
	svc.EnforceFreeLimits(context.Background())
	if got := deployCount(svc, app); got != before {
		t.Errorf("a sweep with nothing to change redeployed: %d deploys, was %d", got, before)
	}
}

func TestAStoppedAppIsLeftForItsResume(t *testing.T) {
	svc, plan, kube, app := runningOn(t, domain.Free, true)
	stored, _ := svc.apps.Get(app.ProjectID, app.ID)
	stored.Status = apphost.StatusStopped
	setStoredApp(svc, stored)
	plan.tier = domain.Standard
	svc.EnforceFreeLimits(context.Background())
	if bps, _ := appliedLimits(kube, app); bps != 1_000_000 {
		t.Errorf("a stopped app is not redeployed by a sweep: %d", bps)
	}
}

func TestTheSweepRecordsWhoRedeployed(t *testing.T) {
	svc, plan, _, app := runningOn(t, domain.Free, true)
	plan.tier = domain.Standard
	svc.EnforceFreeLimits(context.Background())
	latest, _ := svc.deploys.GetLatest(app.ProjectID, app.ID)
	if latest.CreatedBy != FreeLimitsActor {
		t.Errorf("created by %q, want %q", latest.CreatedBy, FreeLimitsActor)
	}
}
