package main

import (
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abusetriage"
	"github.com/excalibase/provisioning-poc/internal/config"
)

// triageDailyCap is the most reports the agent may store in 24 hours.
const triageDailyCap = 1000

// newAbuseTriageHandler serves the read-only triage agent's routes (EXC-756), or is nil while
// FEATURE_BEHAVIOURREVIEW is off or the store keeps no triage tables. The agent can read the
// review queue and post reports; it can stop, limit or dismiss nothing.
func newAbuseTriageHandler(cfg config.AppConfig, store any, mailer *triageMailer) *abusetriage.Handler {
	if !behaviourReviewOn(cfg) {
		return nil
	}
	reports, ok := store.(abusetriage.Store)
	if !ok {
		log.Printf("abuse triage: the platform store keeps no triage tables; the agent routes are not mounted")
		return nil
	}
	config := abusetriage.Config{GrowthFactor: cfg.Behaviour.GrowthFactor, DailyCap: triageDailyCap, Now: time.Now, OwnerRefKey: []byte(cfg.TriageOwnerRefKey)}
	// A typed nil pointer would read as a configured notifier.
	if mailer != nil {
		config.Notifier = mailer
	}
	handler, err := abusetriage.NewHandler(reports, config)
	if err != nil {
		log.Printf("abuse triage: %v; the agent routes are not mounted", err)
		return nil
	}
	return handler
}

// triageKeyError is the boot refusal while behaviour review is on and the owner-reference key is
// missing or short: the agent's routes would otherwise stay silently unmounted.
func triageKeyError(cfg config.AppConfig) error {
	if !behaviourReviewOn(cfg) {
		return nil
	}
	return abusetriage.CheckOwnerKey(cfg.TriageOwnerRefKey)
}
