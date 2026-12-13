package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/creditmeter"
	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

const (
	creditMeterLockID int64 = 0x6372_6564_6d74_0866
	// usageSampleKeep is how long billed samples stay before they are pruned.
	usageSampleKeep = 14 * 24 * time.Hour
)

// creditBurnOn is the one test of whether usage is metered: the flag is on and
// this is the cloud. A self-hosted install is never metered.
func creditBurnOn(cfg config.AppConfig) bool {
	return cfg.IsCloud() && features.Enabled(context.Background(), cfg.Features(), features.CreditBurn)
}

// creditRulesAt says whether the $0 rules (grace, warnings, pauses, refused growth) apply at an
// instant: while credit is metered and, when a billing start date is set, from that date. Before it
// nothing is charged, so nothing can run out.
func creditRulesAt(cfg config.AppConfig, now time.Time) bool {
	start := cfg.Credits.BillingStartsAt
	return creditBurnOn(cfg) && (start.IsZero() || !now.Before(start))
}

// creditRulesOn is creditRulesAt for the present moment.
func creditRulesOn(cfg config.AppConfig) bool { return creditRulesAt(cfg, time.Now()) }

// creditBurnBootCheck refuses to start metering without the ledger and the
// budget: burning credit without admission would let usage outrun the ceiling.
func creditBurnBootCheck(cfg config.AppConfig) error {
	if !creditBurnOn(cfg) {
		return nil
	}
	if err := blueGreenBillingBootCheck(cfg); err != nil {
		return err
	}
	flags, ctx := cfg.Features(), context.Background()
	needs := []struct {
		feature features.Feature
		why     string
	}{
		{features.Credits, "there is no ledger to draw from"},
		{features.PlanBudget, "usage would outrun the ceiling it is billed against"},
	}
	for _, need := range needs {
		if !features.Enabled(ctx, flags, need.feature) {
			return fmt.Errorf("FEATURE_CREDITBURN needs FEATURE_%s on first: %s", strings.ToUpper(string(need.feature)), need.why)
		}
	}
	if cfg.CreditMeter.GraceDays < 1 {
		return fmt.Errorf("FEATURE_CREDITBURN needs CREDIT_GRACE_DAYS of at least 1 (it is %d): a grace of 0 pauses with no time to warn the owners", cfg.CreditMeter.GraceDays)
	}
	if !creditMailConfigured(cfg) {
		return fmt.Errorf("FEATURE_CREDITBURN needs a configured mail sender (EMAIL_PROVIDER with its credentials): owners are mailed before their services pause, and without mail a free org would be paused with no warning")
	}
	return nil
}

// creditMailConfigured says whether the platform can really send mail: the configured provider with
// its credentials, so the noop fallback of a missing key counts as none.
var creditMailConfigured = func(cfg config.AppConfig) bool {
	return email.Configured(buildEmailSender(cfg))
}

func creditPrices(cfg config.AppConfig) creditmeter.Prices {
	m := cfg.CreditMeter
	return creditmeter.Prices{Version: m.PriceVersion, Container: creditRates(m.Container), Database: creditRates(m.Database)}
}

func creditRates(rates config.CreditRates) creditmeter.Rates {
	return creditmeter.Rates{
		VCPUMonth: credits.Micros(rates.VCPUMonthMicros), RAMGiBMonth: credits.Micros(rates.RAMGiBMonthMicros), DiskGiBMonth: credits.Micros(rates.DiskGiBMonthMicros),
	}
}

// creditAllowance is what a plan is never charged for, read from the plan budget's
// table: one source for the ceiling and the allowance. ok is false for a plan the
// meter does not charge (ENTERPRISE, or one it does not know): it is skipped and
// counted, never charged at a zero allowance.
func creditAllowance(cfg config.AppConfig) func(tier string) (creditmeter.Allowance, bool) {
	return func(tier string) (creditmeter.Allowance, bool) {
		var plan config.PlanNumbers
		switch domain.TierType(strings.ToUpper(tier)) {
		case domain.Free:
			plan = cfg.PlanBudget.Free
		case domain.Standard:
			plan = cfg.PlanBudget.Standard
		default:
			return creditmeter.Allowance{}, false
		}
		return creditmeter.Allowance{
			CPUMilli: int64(plan.AllowanceCPUMilli), MemoryBytes: int64(plan.AllowanceMemoryMiB) << 20, DiskBytes: int64(plan.AllowanceDiskGiB) << 30,
		}, true
	}
}

// allowanceSetter is a store that stamps each sample with the plan's allowance.
type allowanceSetter interface {
	SetCreditAllowance(lookup func(tier string) (creditmeter.Allowance, bool))
}

// setCreditAllowance gives the store the plan allowances, while metering is on.
func setCreditAllowance(cfg config.AppConfig, store any) {
	if setter, ok := store.(allowanceSetter); ok && creditBurnOn(cfg) {
		setter.SetCreditAllowance(creditAllowance(cfg))
	}
}

// usageObserving is a store that can sample an org inside a step's transaction.
type usageObserving interface {
	ObserveOrgUsage(ctx context.Context, tx planbudget.Querier, orgID string)
}

// creditObserver is what the plan budget gate calls before each step, so a
// service paused or resized mid-slot still counts for the slot it ran in
// (R14). Nil while metering is off.
func creditObserver(cfg config.AppConfig, store any) planbudget.Observer {
	sampler, ok := store.(usageObserving)
	if !ok || !creditBurnOn(cfg) {
		return nil
	}
	return sampler.ObserveOrgUsage
}

// startCreditMeter samples usage every slot and bills each settled hour, on the
// leading replica only. Nothing runs while the flag is off.
func startCreditMeter(cfg config.AppConfig, sqlStore storage.PlatformStore, svc *credits.Service) func() {
	pg, ok := sqlStore.(*pgstore.Store)
	if !creditBurnOn(cfg) || !ok || svc == nil {
		return func() {
			// metering is off: nothing to sample or bill
		}
	}
	if err := pg.MarkMeteringEnabled(context.Background()); err != nil {
		log.Fatalf("credit meter: record when metering began: %v", err)
	}
	meter := creditmeter.NewMeter(pg, svc, creditPrices(cfg)).WithBillingStart(creditBillingStart(cfg))
	if source, percent, ok := surgeBilling(cfg, pg); ok {
		meter.WithSurgeBilling(source, percent)
		log.Printf("credit meter: billing the warm copies of blue-green switches at %d%% of the app prices", percent)
	}
	sampler := creditmeter.NewSampler(pg)
	lock := leaderLock(sqlStore, creditMeterLockID)
	runner := creditmeter.NewRunner(service.NewLeadership(lock), sampler.Pass, func(ctx context.Context) error {
		err := meter.Run(ctx)
		if _, pruneErr := pg.PruneUsageSamples(ctx, usageSampleKeep); pruneErr != nil {
			log.Printf("credit meter: prune samples: %v", pruneErr)
		}
		return err
	})
	log.Printf("credit meter: on (prices %s)", cfg.CreditMeter.PriceVersion)
	return runner.Start(context.Background())
}

// blueGreenBillingBootCheck refuses to start metering usage while blue-green deploys are on and the second set of
// copies they keep warm is not billed (EXC-918): without FEATURE_APP_SURGE_BILLING a customer could run that set for up
// to an hour and be charged for none of it. It runs only with metering on, so a free install may use blue-green.
func blueGreenBillingBootCheck(cfg config.AppConfig) error {
	flags, ctx := cfg.Features(), context.Background()
	if !features.Enabled(ctx, flags, features.AppBlueGreen) || features.Enabled(ctx, flags, features.AppSurgeBilling) {
		return nil
	}
	return errors.New("FEATURE_CREDITBURN with FEATURE_APP_BLUE_GREEN needs FEATURE_APP_SURGE_BILLING: standby copies would run unbilled")
}

// surgeBilling is the store the meter bills the warm copies of blue-green switches from, and the percent of the app
// prices it bills them at. ok is false while FEATURE_APP_SURGE_BILLING is off, or for a store that keeps no windows.
func surgeBilling(cfg config.AppConfig, store any) (source creditmeter.SurgeSource, percent int64, ok bool) {
	source, can := store.(creditmeter.SurgeSource)
	if !can || !features.Enabled(context.Background(), cfg.Features(), features.AppSurgeBilling) {
		return nil, 0, false
	}
	return source, int64(cfg.CreditMeter.SurgePricePercent), true
}

// surgeRecorder is the store the app deploy service writes the windows of warm copies to: only while usage is metered
// and FEATURE_APP_SURGE_BILLING is on. A store that cannot keep them is an error: the copies would run unbilled.
func surgeRecorder(cfg config.AppConfig, store any) (service.SurgeRecorder, error) {
	if !creditBurnOn(cfg) || !features.Enabled(context.Background(), cfg.Features(), features.AppSurgeBilling) {
		return nil, nil
	}
	recorder, can := store.(service.SurgeRecorder)
	if !can {
		return nil, errors.New("FEATURE_APP_SURGE_BILLING is on but the store cannot record the warm copies: they would run unbilled")
	}
	return recorder, nil
}

// canaryAsker is a cluster client that asks whether a deploy still runs as a canary.
type canaryAsker interface{ SetCanaryStatus(k8s.CanaryStatus) }

// wireAppStandby sets how long a blue-green switch keeps the old copies warm, and where the warm time is written to be billed.
// It also lets the cluster client ask the deploy history which canaries run.
func wireAppStandby(cfg config.AppConfig, svc *service.AppDeployService, store, kube any) {
	svc.SetStandbyLimits(cfg.Standby.DefaultMinutes, cfg.Standby.MaxMinutes)
	recorder, err := surgeRecorder(cfg, store)
	if err != nil {
		log.Fatal(err)
	}
	svc.SetSurgeRecorder(recorder)
	if client, ok := kube.(canaryAsker); ok {
		client.SetCanaryStatus(svc.IsCanary)
	}
}
