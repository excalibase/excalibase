package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestFreeLimitsFollowTheFlagAndThePlanTable(t *testing.T) {
	table := config.FreeLimitsConfig{Free: config.PlanLimits{EgressBitsPerSecond: 1_000_000}}
	off := newFreeLimits(config.AppConfig{AppTmpPercent: 25, FreeLimits: table}, nil)
	if got := off.ForTier(context.Background(), domain.Free); got.EgressBitsPerSecond != 0 {
		t.Errorf("flag off must limit nothing: %+v", got)
	}
	on := newFreeLimits(config.AppConfig{AppTmpPercent: 25, FreeLimits: table, DarkFeatures: []features.Feature{features.FreeLimits}}, nil)
	if got := on.ForTier(context.Background(), domain.Free); got.EgressBitsPerSecond != 1_000_000 {
		t.Errorf("flag on must apply the Free row: %+v", got)
	}
}

func TestTheEgressWatcherStartsOnlyWhereItCanWork(t *testing.T) {
	// A nil runtime, no limiter image and the flag off each start nothing (and must not panic).
	startEgressLimitWatcher(config.AppConfig{AppTmpPercent: 25}, nil)
	startEgressLimitWatcher(config.AppConfig{AppTmpPercent: 25, DarkFeatures: []features.Feature{features.FreeLimits}}, nil)
}
