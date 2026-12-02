package main

import (
	"context"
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
	on := config.AppConfig{DarkFeatures: []features.Feature{features.BehaviourReview}}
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
	on := config.AppConfig{DarkFeatures: []features.Feature{features.BehaviourReview}}
	if newAbuseTriageHandler(on, emptyTriageStore{}, newTriageMailer(&triageMailSender{}, fixedAdmins{})) == nil {
		t.Fatal("a handler with a mailer is mounted")
	}
}
