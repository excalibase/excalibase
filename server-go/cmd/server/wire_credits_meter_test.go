package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/creditmeter"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

func burnConfig(mode string, flags ...features.Feature) config.AppConfig {
	return config.AppConfig{DeploymentMode: mode, DarkFeatures: flags, CreditMeter: config.CreditMeterConfig{
		GraceDays: 7, PriceVersion: "v7",
		Container: config.CreditRates{VCPUMonthMicros: 7_300_000, RAMGiBMonthMicros: 2_900_000, DiskGiBMonthMicros: 50_000},
		Database:  config.CreditRates{VCPUMonthMicros: 12_200_000, RAMGiBMonthMicros: 4_900_000, DiskGiBMonthMicros: 80_000},
	}, PlanBudget: config.PlanBudgetConfig{
		Free:     config.PlanNumbers{AllowanceCPUMilli: 1000, AllowanceMemoryMiB: 1024, AllowanceDiskGiB: 10},
		Standard: config.PlanNumbers{AllowanceDiskGiB: 2},
	}}
}

func TestMeteringRunsOnlyOnACloudInstallWithTheFlagOn(t *testing.T) {
	for name, c := range map[string]struct {
		cfg  config.AppConfig
		want bool
	}{
		"flag off":             {burnConfig("cloud"), false},
		"flag on, cloud":       {burnConfig("cloud", features.CreditBurn), true},
		"flag on, self-hosted": {burnConfig("selfhosted", features.CreditBurn), false},
	} {
		if got := creditBurnOn(c.cfg); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// withMail makes the boot check see a configured mail sender (or none) for the test.
func withMail(t *testing.T, configured bool) {
	t.Helper()
	previous := creditMailConfigured
	creditMailConfigured = func(config.AppConfig) bool { return configured }
	t.Cleanup(func() { creditMailConfigured = previous })
}

func TestBurningCreditNeedsAMailSenderSoNobodyIsPausedUnwarned(t *testing.T) {
	cfg := burnConfig("cloud", features.CreditBurn, features.Credits, features.PlanBudget)
	withMail(t, false)
	err := creditBurnBootCheck(cfg)
	if err == nil || !strings.Contains(err.Error(), "mail sender") || !strings.Contains(err.Error(), "EMAIL_PROVIDER") {
		t.Fatalf("burning credit with no mail sender must refuse to boot and say why: %v", err)
	}
	withMail(t, true)
	if err := creditBurnBootCheck(cfg); err != nil {
		t.Fatalf("with a sender it boots: %v", err)
	}
	withMail(t, false)
	if err := creditBurnBootCheck(burnConfig("cloud", features.Credits, features.PlanBudget)); err != nil {
		t.Fatalf("with the flag off no mail is needed: %v", err)
	}
	if err := creditBurnBootCheck(burnConfig("selfhosted", features.CreditBurn)); err != nil {
		t.Fatalf("a self-hosted install is never metered: %v", err)
	}
}

func TestBurningCreditRefusesAGraceOfLessThanADay(t *testing.T) {
	withMail(t, true)
	cfg := burnConfig("cloud", features.CreditBurn, features.Credits, features.PlanBudget)
	cfg.CreditMeter.GraceDays = 0
	err := creditBurnBootCheck(cfg)
	if err == nil || !strings.Contains(err.Error(), "CREDIT_GRACE_DAYS") {
		t.Fatalf("a grace of 0 would pause with no time to warn: %v", err)
	}
	cfg.CreditMeter.GraceDays = 1
	if err := creditBurnBootCheck(cfg); err != nil {
		t.Fatalf("one day is the least: %v", err)
	}
	cfg.CreditMeter.GraceDays = 0
	if err := creditBurnBootCheck(burnConfig("cloud", features.Credits, features.PlanBudget)); err != nil {
		t.Fatalf("flag off: %v", err)
	}
}

func TestTheNoopEmailProviderCountsAsNoMailSender(t *testing.T) {
	cfg := burnConfig("cloud")
	cfg.EmailProvider = "noop"
	if creditMailConfigured(cfg) {
		t.Fatal("EMAIL_PROVIDER=noop sends nothing")
	}
	cfg.EmailProvider = "ses" // no keys: buildEmailSender falls back to the noop sender
	if creditMailConfigured(cfg) {
		t.Fatal("a provider with no credentials falls back to noop, which sends nothing")
	}
}

func TestBurningCreditNeedsTheLedgerAndTheBudget(t *testing.T) {
	withMail(t, true)
	cases := []struct {
		name  string
		flags []features.Feature
		fails bool
	}{
		{"all off", nil, false},
		{"credits only", []features.Feature{features.Credits}, false},
		{"burn alone", []features.Feature{features.CreditBurn}, true},
		{"burn without the budget", []features.Feature{features.CreditBurn, features.Credits}, true},
		{"burn without credits", []features.Feature{features.CreditBurn, features.PlanBudget}, true},
		{"burn with both", []features.Feature{features.CreditBurn, features.Credits, features.PlanBudget}, false},
	}
	for _, c := range cases {
		err := creditBurnBootCheck(burnConfig("cloud", c.flags...))
		if (err != nil) != c.fails {
			t.Errorf("%s: err %v, want failure %v", c.name, err, c.fails)
		}
	}
}

func TestTheBootCheckFailsBeforeTheCreditsOffShortcut(t *testing.T) {
	err := creditsBootCheck(burnConfig("cloud", features.CreditBurn))
	if err == nil {
		t.Fatal("burning credit with credits off must refuse to boot")
	}
}

func TestSelfHostedIgnoresTheBurnFlag(t *testing.T) {
	if err := creditBurnBootCheck(burnConfig("selfhosted", features.CreditBurn)); err != nil {
		t.Fatalf("a self-hosted install is never metered, so it asks nothing: %v", err)
	}
}

func TestPricesComeFromConfig(t *testing.T) {
	prices := creditPrices(burnConfig("cloud"))
	wantContainer := creditmeter.Rates{VCPUMonth: 7_300_000, RAMGiBMonth: 2_900_000, DiskGiBMonth: 50_000}
	wantDatabase := creditmeter.Rates{VCPUMonth: 12_200_000, RAMGiBMonth: 4_900_000, DiskGiBMonth: 80_000}
	if prices.Version != "v7" || prices.Container != wantContainer || prices.Database != wantDatabase {
		t.Fatalf("%+v", prices)
	}
}

func TestTheAllowanceIsTheOneInThePlanBudget(t *testing.T) {
	allow := creditAllowance(burnConfig("cloud"))
	if got, ok := allow("free"); !ok || got != (creditmeter.Allowance{CPUMilli: 1000, MemoryBytes: 1 << 30, DiskBytes: 10 << 30}) {
		t.Fatalf("free allowance %+v %v", got, ok)
	}
	if got, ok := allow("STANDARD"); !ok || got.DiskBytes != 2<<30 || got.CPUMilli != 0 {
		t.Fatalf("standard allowance %+v %v", got, ok)
	}
}

func TestAPlanThatIsNotFreeOrStandardIsNotMetered(t *testing.T) {
	allow := creditAllowance(burnConfig("cloud"))
	for _, tier := range []string{"ENTERPRISE", "", "mystery"} {
		if got, ok := allow(tier); ok {
			t.Errorf("plan %q must be skipped, not charged at a zero allowance: %+v", tier, got)
		}
	}
}

type fakeAllowanceStore struct {
	lookup func(string) (creditmeter.Allowance, bool)
}

func (f *fakeAllowanceStore) SetCreditAllowance(lookup func(string) (creditmeter.Allowance, bool)) {
	f.lookup = lookup
}

func TestTheStoreIsGivenTheAllowancesOnlyWhileMetering(t *testing.T) {
	off, on := &fakeAllowanceStore{}, &fakeAllowanceStore{}
	setCreditAllowance(burnConfig("cloud"), off)
	setCreditAllowance(burnConfig("cloud", features.CreditBurn), on)
	if off.lookup != nil || on.lookup == nil {
		t.Fatalf("off %v on %v", off.lookup != nil, on.lookup != nil)
	}
}

func TestLotsWaitForTheMeterOnlyWhileMeteringIsOn(t *testing.T) {
	if creditRules(burnConfig("cloud")).Metered {
		t.Fatal("with metering off a lot expires by the clock")
	}
	if !creditRules(burnConfig("cloud", features.CreditBurn)).Metered {
		t.Fatal("with metering on a lot expires once the watermark passes it")
	}
}

func TestTheMeterStartsNothingWhileOff(t *testing.T) {
	stop := startCreditMeter(burnConfig("cloud"), nil, nil)
	stop()
}

type fakeObserving struct{ orgs []string }

func (f *fakeObserving) ObserveOrgUsage(_ context.Context, _ planbudget.Querier, orgID string) {
	f.orgs = append(f.orgs, orgID)
}

func TestTheGateIsGivenTheSamplingObserverOnlyWhileMetering(t *testing.T) {
	store := &fakeObserving{}
	if creditObserver(burnConfig("cloud"), store) != nil {
		t.Fatal("no observer while metering is off")
	}
	if creditObserver(burnConfig("cloud", features.CreditBurn), struct{}{}) != nil {
		t.Fatal("a store that cannot sample gets no observer")
	}
	observer := creditObserver(burnConfig("cloud", features.CreditBurn), store)
	if observer == nil {
		t.Fatal("metering on: the gate must sample before each step")
	}
	observer(context.Background(), nil, "org-9")
	if len(store.orgs) != 1 || store.orgs[0] != "org-9" {
		t.Fatalf("the observer must sample the org of the step: %v", store.orgs)
	}
}

func TestMeteringRefusesToBootWithBlueGreenWhileSurgeIsNotBilled(t *testing.T) {
	burn := []features.Feature{features.CreditBurn, features.Credits, features.PlanBudget}
	if err := creditBurnBootCheck(burnConfig("cloud", append(burn, features.AppBlueGreen)...)); err == nil || !strings.Contains(err.Error(), "FEATURE_APP_SURGE_BILLING") {
		t.Fatalf("err %v: a second set of copies would run unbilled", err)
	}
	if err := creditBurnBootCheck(burnConfig("cloud", append(burn, features.AppBlueGreen, features.AppSurgeBilling)...)); err != nil && strings.Contains(err.Error(), "SURGE") {
		t.Fatalf("blue-green with its warm copies billed must not be refused for billing: %v", err)
	}
	if err := creditBurnBootCheck(burnConfig("cloud", burn...)); err != nil && strings.Contains(err.Error(), "surge") {
		t.Fatalf("metering without blue-green must not be refused for billing: %v", err)
	}
	if err := creditBurnBootCheck(burnConfig("cloud", features.AppBlueGreen)); err != nil {
		t.Fatalf("blue-green with metering off is allowed: %v", err)
	}
	if err := creditBurnBootCheck(burnConfig("selfhosted", features.CreditBurn, features.AppBlueGreen)); err != nil {
		t.Fatalf("a self-hosted install is never metered: %v", err)
	}
}

type fakeSurgeStore struct{}

func (fakeSurgeStore) SurgeWindows(context.Context, string, time.Time, time.Time) ([]creditmeter.SurgeWindow, error) {
	return nil, nil
}
func (fakeSurgeStore) OpenSurge(context.Context, apphost.SurgeWindow) error           { return nil }
func (fakeSurgeStore) CloseAppSurge(context.Context, string, string, time.Time) error { return nil }

func TestSurgeBillingIsWiredOnlyWithItsFlagAndAStoreThatKeepsWindows(t *testing.T) {
	cfg := burnConfig("cloud", features.CreditBurn, features.AppSurgeBilling)
	cfg.CreditMeter.SurgePricePercent = 40
	if _, percent, ok := surgeBilling(cfg, fakeSurgeStore{}); !ok || percent != 40 {
		t.Fatalf("surge billing on: ok %v, %d%%", ok, percent)
	}
	if _, _, ok := surgeBilling(burnConfig("cloud", features.CreditBurn), fakeSurgeStore{}); ok {
		t.Fatal("the meter bills surge with the flag off")
	}
	if _, _, ok := surgeBilling(cfg, struct{}{}); ok {
		t.Fatal("a store with no windows was asked for them")
	}
}

func TestWarmCopiesAreRecordedOnlyWhileUsageIsMeteredAndSurgeBillingIsOn(t *testing.T) {
	recorder, err := surgeRecorder(burnConfig("cloud", features.CreditBurn, features.AppSurgeBilling), fakeSurgeStore{})
	if recorder == nil || err != nil {
		t.Fatalf("metering and surge billing on: the windows are recorded, got %v, %v", recorder, err)
	}
	for name, cfg := range map[string]config.AppConfig{
		"flag off":    burnConfig("cloud", features.CreditBurn),
		"not metered": burnConfig("cloud", features.AppSurgeBilling),
		"self-hosted": burnConfig("selfhosted", features.CreditBurn, features.AppSurgeBilling),
	} {
		if recorder, err := surgeRecorder(cfg, fakeSurgeStore{}); recorder != nil || err != nil {
			t.Errorf("%s: windows are recorded (%v, %v)", name, recorder, err)
		}
	}
}

func TestSurgeBillingOnWithAStoreThatCannotRecordRefusesToBoot(t *testing.T) {
	if _, err := surgeRecorder(burnConfig("cloud", features.CreditBurn, features.AppSurgeBilling), struct{}{}); err == nil {
		t.Fatal("the warm copies would run unbilled and the server booted")
	}
	if _, err := surgeRecorder(burnConfig("cloud", features.AppSurgeBilling), struct{}{}); err != nil {
		t.Fatalf("metering off needs no store: %v", err)
	}
}
