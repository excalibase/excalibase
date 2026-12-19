package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	creditsSweepLockID   int64 = 0x6372_6564_7377_0866
	creditsSweepInterval       = time.Minute
)

func creditsOn(cfg config.AppConfig) bool {
	return features.Enabled(context.Background(), cfg.Features(), features.Credits)
}

func creditRules(cfg config.AppConfig) credits.Rules {
	c := cfg.Credits
	return credits.Rules{
		TrialAmount: credits.FromDollars(int64(c.TrialDollars)), TrialDays: c.TrialDays,
		AdminCap: credits.FromDollars(int64(c.AdminGrantCapDollars)), TermsVersion: c.TermsVersion,
		Metered: creditBurnOn(cfg), NoExpiryBefore: c.BillingStartsAt,
	}
}

// buildCreditsService is the credit rules over the platform store, or nil when
// the store keeps no ledger.
func buildCreditsService(cfg config.AppConfig, sqlStore storage.PlatformStore) *credits.Service {
	ledger, ok := sqlStore.(credits.Ledger)
	if !ok {
		return nil
	}
	return credits.NewService(ledger, creditRules(cfg), nil)
}

func newCreditsHandler(cfg config.AppConfig, svc *credits.Service, sqlStore storage.PlatformStore) *handler.CreditsHandler {
	if svc == nil {
		return nil
	}
	return handler.NewCreditsHandler(svc, sqlStore, cfg.Credits.TermsURL)
}

// startCreditsSweeper expires lots, grants the sign-up credit to whoever a
// direct call missed and serves the queue; nothing runs while the flag is off.
func startCreditsSweeper(cfg config.AppConfig, sqlStore storage.PlatformStore, svc *credits.Service) func() {
	if !creditsOn(cfg) || svc == nil {
		return func() {
			// credits are off: nothing to sweep
		}
	}
	lock := leaderLock(sqlStore, creditsSweepLockID)
	log.Printf("credits: on (trial %d dollars, %d days)", cfg.Credits.TrialDollars, cfg.Credits.TrialDays)
	return svc.StartSweeper(context.Background(), service.NewLeadership(lock), creditsSweepInterval)
}

// mountCredits adds the credit routes to the org handler and returns the gate
// the person routes use.
func mountCredits(d *handlerDeps) func(http.Handler) http.Handler {
	gate := features.Require(d.features, features.Credits)
	if d.creditsHandler != nil && d.studioMFAHandler != nil {
		// Every grant of credit asks the admin's current two-step code again.
		d.creditsHandler.SetStepUp(d.studioMFAHandler)
	}
	if d.creditsHandler != nil && d.orgHandler != nil {
		d.orgHandler.SetCredits(d.creditsHandler, gate)
	}
	return gate
}

// errFreeLimitsOff refuses credits while the plan limits are off. No credit code reads the plan limits: the
// pairing is a policy, so the message says what it protects and what to set.
var errFreeLimitsOff = errors.New("FEATURE_CREDITS needs FEATURE_FREELIMITS on first (Helm: features.freeLimits=true): a sign-up credit lets an account run containers, and the plan's outbound bandwidth cap and WebSocket rule are the abuse floor under it. Turn FEATURE_FREELIMITS on, or FEATURE_CREDITS off")

// creditsBootCheck refuses to start with credits on while the free plan limits
// (EXC-899) are off: they are the anti-abuse floor under the sign-up grant.
// With credits off it asks nothing.
func creditsBootCheck(cfg config.AppConfig) error {
	if err := creditBurnBootCheck(cfg); err != nil {
		return err
	}
	flags := cfg.Features()
	ctx := context.Background()
	if !features.Enabled(ctx, flags, features.Credits) || features.Enabled(ctx, flags, features.FreeLimits) {
		return nil
	}
	return errFreeLimitsOff
}

// creditSignup is the credit ledger's side of sign-up and verification; with the flag off it does nothing.
type creditSignup struct {
	svc   *credits.Service
	flags features.Flags
}

func (c creditSignup) on(ctx context.Context) bool {
	return c.svc != nil && features.Enabled(ctx, c.flags, features.Credits)
}

func (c creditSignup) RecordTerms(ctx context.Context, userID, version string) {
	if !c.on(ctx) {
		return
	}
	if err := c.svc.RecordTerms(ctx, userID, version); err != nil {
		log.Printf("WARN: credits: record terms for %s: %v", userID, err)
	}
}

func (c creditSignup) GrantOnVerified(ctx context.Context, userID string) {
	if !c.on(ctx) {
		return
	}
	if c.holdsClaim(ctx, userID) {
		return
	}
	if _, err := c.svc.GrantTrial(ctx, userID); err != nil {
		log.Printf("WARN: credits: grant on verification for %s: %v", userID, err)
	}
}

// holdsClaim says the person already has their one sign-up claim, granted or refused, so a repeat sign-in
// need not take the grant lock. A read that fails falls through to the grant, which decides for itself.
func (c creditSignup) holdsClaim(ctx context.Context, userID string) bool {
	state, err := c.svc.TrialState(ctx, userID)
	return err == nil && (state.State == "granted" || state.State == "refused")
}

// wireCreditSignup connects sign-up and every verification path to the ledger.
func wireCreditSignup(cfg config.AppConfig, svc *credits.Service, authHandler *handler.AuthHandler, verifier *handler.EmailVerifier) {
	signup := creditSignup{svc: svc, flags: cfg.Features()}
	if authHandler != nil {
		authHandler.SetCreditSignup(signup)
	}
	if verifier != nil {
		verifier.SetCreditSignup(signup)
	}
}
