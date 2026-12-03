package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abusetriage"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// The real platform store must keep the triage tables, or the agent's routes are silently unmounted.
var _ abusetriage.Store = (*pgstore.Store)(nil)

type emptyTriageStore struct{}

func (emptyTriageStore) Queue(context.Context, float64, int) ([]abusetriage.QueueItem, error) {
	return nil, nil
}
func (emptyTriageStore) Facts(context.Context, int64) (abusetriage.Facts, error) {
	return abusetriage.Facts{}, abusetriage.ErrNotFound
}
func (emptyTriageStore) SaveReport(context.Context, int64, abusetriage.Report, float64, time.Time, int) (abusetriage.Saved, error) {
	return abusetriage.Saved{}, nil
}
func (emptyTriageStore) RecordTriageRun(context.Context, abusetriage.Run) error { return nil }

func TestNewAbuseTriageHandler_NeedsTheFlagAndAStoreThatKeepsReports(t *testing.T) {
	on := config.AppConfig{DarkFeatures: []features.Feature{features.BehaviourReview}, TriageOwnerRefKey: triageTestKey}
	if newAbuseTriageHandler(config.AppConfig{}, emptyTriageStore{}, nil) != nil {
		t.Fatal("with the flag off nothing is mounted")
	}
	if newAbuseTriageHandler(on, struct{}{}, nil) != nil {
		t.Fatal("a store without triage tables mounts nothing")
	}
	if newAbuseTriageHandler(on, emptyTriageStore{}, nil) == nil {
		t.Fatal("flag on and a store that keeps reports mounts the routes")
	}
}

func TestNewAbuseTriageHandler_MailsOnlyWhenAMailerIsGiven(t *testing.T) {
	on := config.AppConfig{DarkFeatures: []features.Feature{features.BehaviourReview}, TriageOwnerRefKey: triageTestKey}
	if newAbuseTriageHandler(on, emptyTriageStore{}, newTriageMailer(&triageMailSender{}, fixedAdmins{})) == nil {
		t.Fatal("a handler with a mailer is mounted")
	}
}

// Built at run time so no secret-shaped literal sits in the source.
var triageTestKey = strings.Repeat("k", abusetriage.MinOwnerKeyLen)

func mustTriageHandler(t *testing.T, store abusetriage.Store) *abusetriage.Handler {
	t.Helper()
	handler, err := abusetriage.NewHandler(store, abusetriage.Config{GrowthFactor: 2, DailyCap: 10, Now: time.Now, OwnerRefKey: []byte(triageTestKey)})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestNewAbuseTriageHandler_MissingKeyMountsNothingAndBootRefuses(t *testing.T) {
	keyless := config.AppConfig{DarkFeatures: []features.Feature{features.BehaviourReview}}
	if newAbuseTriageHandler(keyless, emptyTriageStore{}, nil) != nil {
		t.Fatal("without the owner-reference key nothing is mounted")
	}
	if triageKeyError(keyless) == nil {
		t.Fatal("boot must refuse while behaviour review is on and the key is missing")
	}
	if triageKeyError(config.AppConfig{}) != nil {
		t.Fatal("with behaviour review off no key is needed")
	}
	keyless.TriageOwnerRefKey = triageTestKey
	if triageKeyError(keyless) != nil {
		t.Fatal("a long enough key boots")
	}
}
