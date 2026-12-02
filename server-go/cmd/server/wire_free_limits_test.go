package main

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestFreeLimitsFollowTheFlagAndThePlanTable(t *testing.T) {
	table := config.FreeLimitsConfig{Free: config.PlanLimits{EgressBitsPerSecond: 1_000_000}}
	off := newFreeLimits(config.AppConfig{AppTmpPercent: 25, FreeLimits: table}, nil, nil)
	if got := off.ForTier(context.Background(), domain.Free); got.EgressBitsPerSecond != 0 {
		t.Errorf("flag off must limit nothing: %+v", got)
	}
	on := newFreeLimits(config.AppConfig{AppTmpPercent: 25, FreeLimits: table, DarkFeatures: []features.Feature{features.FreeLimits}}, nil, nil)
	if got := on.ForTier(context.Background(), domain.Free); got.EgressBitsPerSecond != 1_000_000 {
		t.Errorf("flag on must apply the Free row: %+v", got)
	}
}

func TestTheEgressWatcherStartsOnlyWhereItCanWork(t *testing.T) {
	// A nil runtime, no limiter image and the flag off each start nothing (and must not panic).
	startEgressLimitWatcher(config.AppConfig{AppTmpPercent: 25}, nil)
	startEgressLimitWatcher(config.AppConfig{AppTmpPercent: 25, DarkFeatures: []features.Feature{features.FreeLimits}}, nil)
}

func TestASingleHostWithoutALimiterImageIsFlaggedWhenLimitsAreOn(t *testing.T) {
	cfg := config.AppConfig{AppTmpPercent: 25, ProvisionerMode: "docker"}
	warnIfLimitsCannotBeEnforced(cfg)
	if !metrics.FreeLimitsUnenforced(reasonNoLimiterImage) {
		t.Fatal("a single host with no limiter image must raise the unenforced metric")
	}
	cfg.SingleHostApps.EgressLimiterImage = "excalibase/egress-limiter@sha256:" + strings.Repeat("a", 64)
	warnIfLimitsCannotBeEnforced(cfg)
	if metrics.FreeLimitsUnenforced(reasonNoLimiterImage) {
		t.Error("with the image set the metric must clear")
	}
	cfg.SingleHostApps.EgressLimiterImage = ""
	cfg.ProvisionerMode = "k8s"
	warnIfLimitsCannotBeEnforced(cfg)
	if metrics.FreeLimitsUnenforced(reasonNoLimiterImage) {
		t.Error("Kubernetes needs no limiter image")
	}
}

func TestTheLimitSweeperStartsOnlyWithTheFlagOn(t *testing.T) {
	// Off, or without the service, nothing starts and the stop is safe to call.
	startFreeLimitSweeper(config.AppConfig{AppTmpPercent: 25, AppHostingEnabled: true}, nil, nil, nil)()
	apps := &service.AppDeployService{}
	startFreeLimitSweeper(config.AppConfig{AppTmpPercent: 25, AppHostingEnabled: true}, nil, apps, nil)()
}

func TestTheLimitSweeperRunsWithTheFlagOnAndStopsOnRequest(t *testing.T) {
	cfg := config.AppConfig{AppTmpPercent: 25, AppHostingEnabled: true, DarkFeatures: []features.Feature{features.FreeLimits}}
	stop := startFreeLimitSweeper(cfg, nil, service.NewAppDeployService(nil, nil, nil, nil, nil, k8s.AppRenderOptions{}), nil)
	stop()
}

func TestAppsAreWiredToTheirPlansLimits(t *testing.T) {
	apps := service.NewAppDeployService(nil, nil, nil, nil, nil, k8s.AppRenderOptions{})
	wireAppFreeLimits(config.AppConfig{AppTmpPercent: 25}, apps, nil, nil, nil)
}

func TestASingleHostSaysItsSharedFunctionRuntimeCannotBeCapped(t *testing.T) {
	warnIfLimitsCannotBeEnforced(config.AppConfig{ProvisionerMode: "docker"})
	if !metrics.FreeLimitsUnenforced(reasonSharedFunctionRuntime) {
		t.Error("a single host must report that function traffic is not capped per project")
	}
	warnIfLimitsCannotBeEnforced(config.AppConfig{ProvisionerMode: "k8s"})
	if metrics.FreeLimitsUnenforced(reasonSharedFunctionRuntime) {
		t.Error("a cluster caps each project's runtime, so nothing to report")
	}
}

func TestTheLimitSweeperAlsoRunsWithAppHostingOffSoFunctionRuntimesAreCapped(t *testing.T) {
	cfg := config.AppConfig{AppTmpPercent: 25, AppHostingEnabled: false, DarkFeatures: []features.Feature{features.FreeLimits}}
	apps := service.NewAppDeployService(nil, nil, nil, nil, nil, k8s.AppRenderOptions{})
	stop := startFreeLimitSweeper(cfg, nil, apps, nil)
	stop()
	if !apps.RolloutsSettled() {
		t.Error("with app hosting off there are no deploys to settle, so the limits sweep must not wait for them")
	}
}

func TestTheLimitSweeperWaitsForRolloutsWhileAppHostingIsOn(t *testing.T) {
	cfg := config.AppConfig{AppTmpPercent: 25, AppHostingEnabled: true, DarkFeatures: []features.Feature{features.FreeLimits}}
	apps := service.NewAppDeployService(nil, nil, nil, nil, nil, k8s.AppRenderOptions{})
	startFreeLimitSweeper(cfg, nil, apps, nil)()
	if apps.RolloutsSettled() {
		t.Error("with app hosting on, deploys still have to settle before the limits sweep")
	}
}

func TestTheLimitSweeperDoesNotMarkRolloutsSettledWhileTheFlagIsOff(t *testing.T) {
	apps := service.NewAppDeployService(nil, nil, nil, nil, nil, k8s.AppRenderOptions{})
	startFreeLimitSweeper(config.AppConfig{AppTmpPercent: 25}, nil, apps, nil)()
	if apps.RolloutsSettled() {
		t.Error("nothing starts with the flag off")
	}
}
