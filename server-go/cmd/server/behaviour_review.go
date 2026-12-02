package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// reviewTables is what the detector needs from the platform store.
type reviewTables interface {
	behaviour.History
	behaviour.Directory
	behaviour.Reviews
	behaviour.Runs
}

func behaviourReviewOn(cfg config.AppConfig) bool {
	return features.Enabled(context.Background(), cfg.Features(), features.BehaviourReview)
}

// behaviourSampler builds the behaviour detector for the metrics loop (EXC-844),
// or nil while its flag is off or the store keeps no review tables. It reads
// the meter's history and writes reviews; it can stop or limit nothing.
func behaviourSampler(cfg config.AppConfig, store any, blind behaviour.BlindAlert) service.LoopSampler {
	if !behaviourReviewOn(cfg) {
		return nil
	}
	tables, ok := store.(reviewTables)
	if !ok {
		log.Printf("behaviour review: the platform store keeps no review tables; off")
		return nil
	}
	log.Printf("behaviour review: on (%s)", cfg.ProvisionerMode)
	return behaviour.NewDetector(behaviour.DetectorDeps{History: tables, Directory: tables, Reviews: tables, Runs: tables, Blind: blind}, cfg.Behaviour)
}

// auditedReviews is what the staff review routes need from the platform store.
type auditedReviews interface {
	handler.BehaviourReviews
	handler.AuditLogger
}

// newAdminBehaviourHandler serves the review list and dismissals to staff, or
// is nil when the store keeps no review tables. It reads whatever the detector
// wrote, so it needs no flag: with the detector off the list is empty.
func newAdminBehaviourHandler(cfg config.AppConfig, store any) *handler.AdminBehaviourHandler {
	reviews, ok := store.(auditedReviews)
	if !ok {
		log.Printf("behaviour review: the platform store keeps no review tables; the admin routes are not mounted")
		return nil
	}
	staleAfter := behaviourStaleAfter(cfg)
	runs, _ := store.(handler.RunStates)
	return handler.NewAdminBehaviourHandler(reviews, reviews, cfg.Behaviour.MuteDays).
		WithDetection(runs, behaviourReviewOn(cfg), staleAfter, time.Now)
}

// behaviourBlindAlert is the platform alert detection raises while it cannot
// see, mailed to the admins when a mailer exists; nil without the alert service.
func behaviourBlindAlert(alerts *service.AlertingService, notifier service.AlertNotifier) behaviour.BlindAlert {
	if alerts == nil {
		return nil
	}
	return service.NewBehaviourBlindAlert(alerts, notifier, time.Now)
}

// measurementFlagsError refuses a review flag without the meter that feeds it.
// With the meter off the detector sees no data and raises nothing, so every app
// would pass without anyone having looked. There is no escape flag.
func measurementFlagsError(meterOn, reviewOn bool) error {
	if reviewOn && !meterOn {
		return errors.New("FEATURE_BEHAVIOURREVIEW needs FEATURE_NETMETER: with the meter off the detector sees nothing and every app would pass unchecked")
	}
	return nil
}

// measurementBuiltError refuses to start when a flag is on and what it names
// was not built: the flag would read as on while nothing is measured.
func measurementBuiltError(meterOn, reviewOn, meterBuilt, detectorBuilt, tablesKept bool) error {
	if !meterOn && !reviewOn {
		return nil
	}
	if !tablesKept {
		return errors.New("FEATURE_NETMETER or FEATURE_BEHAVIOURREVIEW is on but the platform store keeps no metrics tables")
	}
	if meterOn && !meterBuilt {
		return errors.New("FEATURE_NETMETER is on but the meter could not be built (see the net meter log line above)")
	}
	if reviewOn && !detectorBuilt {
		return errors.New("FEATURE_BEHAVIOURREVIEW is on but the detector could not be built (see the behaviour review log line above)")
	}
	return nil
}

const (
	behaviourWatchdogLockID   int64 = 0x6168_0acb_b0a7_c4d0
	behaviourWatchdogInterval       = time.Minute
)

// behaviourStaleAfter is how long without a run before detection counts as stopped.
func behaviourStaleAfter(cfg config.AppConfig) time.Duration { return 3 * cfg.Behaviour.EvalEvery }

// startBehaviourWatchdog raises the blind alert when the detection loop has stopped running,
// which the detector cannot do itself. It is idle while the review flag is off or nothing can alert.
func startBehaviourWatchdog(cfg config.AppConfig, store any, blind behaviour.BlindAlert) func() {
	idle := func() {
		// detection off, or no ledger or alert to watch
	}
	runs, hasRuns := store.(behaviour.RunStates)
	locked, hasLock := store.(storage.PlatformStore)
	if !behaviourReviewOn(cfg) || blind == nil || !hasRuns || !hasLock {
		return idle
	}
	return runBehaviourWatchdog(cfg, runs, blind, service.NewLeadership(leaderLock(locked, behaviourWatchdogLockID)), behaviourWatchdogInterval)
}

func runBehaviourWatchdog(cfg config.AppConfig, runs behaviour.RunStates, blind behaviour.BlindAlert, leader behaviour.Leader, every time.Duration) func() {
	watchdog := behaviour.NewWatchdog(runs, blind, behaviourStaleAfter(cfg), time.Now)
	return watchdog.Start(context.Background(), leader, every)
}
