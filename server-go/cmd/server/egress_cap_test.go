package main

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/egresscap"
	"github.com/excalibase/provisioning-poc/internal/email"
)

type fakeCapStore struct{ over bool }

func (fakeCapStore) MonthTxBytes(context.Context, time.Time) (map[string]float64, error) {
	return nil, nil
}
func (fakeCapStore) ReviewDirectory(context.Context) ([]behaviour.Subject, map[string]behaviour.Subject, error) {
	return nil, nil, nil
}
func (fakeCapStore) RecordCap(context.Context, egresscap.Cap) (bool, error) { return false, nil }
func (fakeCapStore) UnnotifiedCaps(context.Context, time.Time) ([]egresscap.Cap, error) {
	return nil, nil
}
func (fakeCapStore) MarkNotified(context.Context, string, time.Time, time.Time) error { return nil }
func (fakeCapStore) PruneCaps(context.Context, time.Time) error                       { return nil }
func (c fakeCapStore) ProjectOverEgressCap(context.Context, string, time.Time) (bool, error) {
	return c.over, nil
}
func (fakeCapStore) RecordFinding(context.Context, behaviour.Finding, time.Time, behaviour.Rules) (behaviour.Outcome, error) {
	return behaviour.OutcomeOpened, nil
}

func capConfig(t *testing.T, freeLimits, netMeter string) config.AppConfig {
	t.Helper()
	t.Setenv("FEATURE_FREELIMITS", freeLimits)
	return netMeterConfig(t, "", netMeter)
}

func TestEgressCap_OffUnlessFreeLimitsAndTheMeterAreBothOn(t *testing.T) {
	for _, tc := range []struct{ freeLimits, netMeter string }{{"", ""}, {"true", ""}, {"", "true"}} {
		cfg := capConfig(t, tc.freeLimits, tc.netMeter)
		if egressCapEnforcer(cfg, fakeCapStore{}, func() {}, nil) != nil {
			t.Errorf("freelimits=%q netmeter=%q: the cap needs the limits and the numbers", tc.freeLimits, tc.netMeter)
		}
	}
	if egressCapEnforcer(capConfig(t, "true", "true"), fakeCapStore{}, func() {}, nil) == nil {
		t.Error("both flags on and the tables there: the enforcer runs")
	}
}

func TestEgressCap_NeedsTheStoreToKeepTheTables(t *testing.T) {
	if egressCapEnforcer(capConfig(t, "true", "true"), struct{}{}, func() {}, nil) != nil {
		t.Error("a store without the cap tables: off")
	}
}

func TestEgressCap_TheResolverReadsTheLedgerOnlyWhenTheStoreKeepsOne(t *testing.T) {
	if egressCapsOf(struct{}{}) != nil {
		t.Error("no ledger, no caps source")
	}
	cfg := capConfig(t, "true", "true")
	cfg.FreeLimits.FreeCap = config.EgressCap{MonthlyBytes: 10, ThrottleBitsPerSecond: 8_000}
	resolver := newFreeLimits(cfg, nil, egressCapsOf(fakeCapStore{over: true}))
	if got := resolver.ForProjectTier(context.Background(), "p", domain.Free).EgressBitsPerSecond; got != 8_000 {
		t.Errorf("a capped project is throttled through the wired resolver: %d", got)
	}
}

func TestEgressCap_NoMailerNoNotifier(t *testing.T) {
	if egressCapNotifier(config.AppConfig{}, email.NewNoopSender(), nil) != nil {
		t.Error("without a mail sender nobody is mailed, and the cap still applies")
	}
}

func TestEgressCap_StartDoesNothingWhileOffAndStopIsSafe(t *testing.T) {
	startEgressCap(capConfig(t, "", ""), nil, nil, nil)()
	startEgressCap(capConfig(t, "true", "true"), nil, nil, nil)()
}
