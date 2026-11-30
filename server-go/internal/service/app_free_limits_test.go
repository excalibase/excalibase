package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

var testLimitsTable = config.FreeLimitsConfig{
	Free:     config.PlanLimits{EgressBitsPerSecond: 1_000_000, DenyWebSocket: true},
	Standard: config.PlanLimits{},
}

func limitsFor(plans freelimits.PlanTiers, on bool) *freelimits.Resolver {
	flags := features.NewStatic()
	if on {
		flags = features.NewStatic(features.FreeLimits)
	}
	return freelimits.New(flags, testLimitsTable, plans)
}

const egressKey = "kubernetes.io/egress-bandwidth"

func deployAndRead(t *testing.T, tier domain.TierType, resolver func(*AppDeployService)) map[string]string {
	t.Helper()
	app := sampleDeployApp()
	app.Tier = tier
	svc, _, kube := newDeployTestService(t, app)
	resolver(svc)
	if _, err := svc.DeployAppAs(context.Background(), app.ProjectID, app.ID, apphost.DeployOrigin{Actor: "dev"}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	workload := kube.AppWorkloads[testDeployNamespace+"/"+k8s.AppObjectName(app.Name)]
	if workload == nil {
		t.Fatalf("nothing was applied: %v", kube.Calls)
	}
	out := map[string]string{}
	for k, v := range workload.Deployment.Spec.Template.Annotations {
		out[k] = v
	}
	if workload.Limits.DenyWebSocket {
		out["deny-websocket"] = "true"
	}
	return out
}

func TestADeployOfAFreeAppCarriesTheFreeCap(t *testing.T) {
	got := deployAndRead(t, domain.Free, func(s *AppDeployService) {
		s.SetFreeLimits(limitsFor(fixedPlan{tier: domain.Free}, true))
	})
	if got[egressKey] != "1000000" || got["deny-websocket"] != "true" {
		t.Errorf("%v", got)
	}
}

func TestADeployOfAPaidAppCarriesNoCap(t *testing.T) {
	got := deployAndRead(t, domain.Standard, func(s *AppDeployService) {
		s.SetFreeLimits(limitsFor(fixedPlan{tier: domain.Standard}, true))
	})
	if _, capped := got[egressKey]; capped || got["deny-websocket"] != "" {
		t.Errorf("a paid plan has no cap: %v", got)
	}
}

func TestWithTheFlagOffADeployOfAFreeAppIsNotLimited(t *testing.T) {
	got := deployAndRead(t, domain.Free, func(s *AppDeployService) {
		s.SetFreeLimits(limitsFor(fixedPlan{tier: domain.Free}, false))
	})
	if _, capped := got[egressKey]; capped {
		t.Errorf("flag off: %v", got)
	}
}

func TestAnUnverifiedAccountIsNotLimitedAnyMoreThanAVerifiedOneOnTheSamePlan(t *testing.T) {
	// The limit follows the plan alone; nothing about trust reaches the resolver.
	a := deployAndRead(t, domain.Free, func(s *AppDeployService) { s.SetFreeLimits(limitsFor(fixedPlan{tier: domain.Free}, true)) })
	b := deployAndRead(t, domain.Free, func(s *AppDeployService) { s.SetFreeLimits(limitsFor(fixedPlan{tier: domain.Free}, true)) })
	if a[egressKey] != b[egressKey] || a[egressKey] == "" {
		t.Errorf("%v vs %v", a, b)
	}
}

func TestAResumedAppRoutesWithItsPlansWebSocketRule(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.SetFreeLimits(limitsFor(fixedPlan{tier: domain.Free}, true))
	if err := f.svc.restoreRoutes(context.Background(), testDeployNamespace, f.app); err != nil {
		t.Fatalf("restoreRoutes: %v", err)
	}
	if !f.kube.RestoredRouteOptions[f.key()].DenyWebSocket {
		t.Errorf("a resumed free app must keep its route refusing WebSockets: %+v", f.kube.RestoredRouteOptions)
	}
}

func TestAResumedAppWhosePlanCannotBeReadRoutesWithTheFreeRule(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.SetFreeLimits(limitsFor(fixedPlan{err: errors.New("db down")}, true))
	if err := f.svc.restoreRoutes(context.Background(), testDeployNamespace, f.app); err != nil {
		t.Fatalf("restoreRoutes: %v", err)
	}
	if !f.kube.RestoredRouteOptions[f.key()].DenyWebSocket {
		t.Errorf("fail closed: %+v", f.kube.RestoredRouteOptions)
	}
}

func TestACustomDomainOfAFreeAppIsSyncedWithTheWebSocketRule(t *testing.T) {
	f := newDomainFixture(t)
	f.deploys.SetFreeLimits(limitsFor(fixedPlan{tier: domain.Free}, true))
	if err := f.svc.SyncApp(context.Background(), testDeployNamespace, f.app); err != nil {
		t.Fatalf("SyncApp: %v", err)
	}
	if !f.kube.DomainOptions[testDeployNamespace+"/"+f.app.ID].Route.DenyWebSocket {
		t.Errorf("a custom domain must not be a way round the plan: %+v", f.kube.DomainOptions)
	}
}

func TestACustomDomainOfAPaidAppIsSyncedWithoutIt(t *testing.T) {
	f := newDomainFixture(t)
	f.deploys.SetFreeLimits(limitsFor(fixedPlan{tier: domain.Standard}, true))
	if err := f.svc.SyncApp(context.Background(), testDeployNamespace, f.app); err != nil {
		t.Fatalf("SyncApp: %v", err)
	}
	if f.kube.DomainOptions[testDeployNamespace+"/"+f.app.ID].Route.DenyWebSocket {
		t.Error("a paid plan allows WebSockets")
	}
}

func TestAResumedFreeAppsRouteKeepsItsEdgeBandwidthLimit(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.SetFreeLimits(limitsFor(fixedPlan{tier: domain.Free}, true))
	if err := f.svc.restoreRoutes(context.Background(), testDeployNamespace, f.app); err != nil {
		t.Fatalf("restoreRoutes: %v", err)
	}
	if f.kube.RestoredRouteOptions[f.key()].EgressBitsPerSecond != 1_000_000 {
		t.Errorf("a resumed app must keep the edge cap: %+v", f.kube.RestoredRouteOptions)
	}
}

// EXC-844: a deploy or a new app of a project over its monthly allowance renders at the throttle, not the plan rate.
func TestADeployOfAProjectOverItsMonthlyCapRendersAtTheThrottle(t *testing.T) {
	over := &monthlyCaps{}
	over.over.Store(true)
	got := deployAndRead(t, domain.Free, func(s *AppDeployService) {
		plans := fixedPlan{tier: domain.Free}
		s.SetFreeLimits(freelimits.New(features.NewStatic(features.FreeLimits), capTableFor(64_000), plans).WithEgressCaps(over, time.Now))
	})
	if got[egressKey] != "64000" {
		t.Errorf("a capped project's deploy must carry the throttle: %v", got)
	}
}
