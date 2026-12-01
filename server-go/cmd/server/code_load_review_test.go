package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
)

type directoryStub struct {
	projects map[string]behaviour.Subject
	err      error
}

func (d directoryStub) ReviewDirectory(context.Context) ([]behaviour.Subject, map[string]behaviour.Subject, error) {
	return nil, d.projects, d.err
}

type reviewsSpy struct{ findings []behaviour.Finding }

func (r *reviewsSpy) RecordFinding(_ context.Context, f behaviour.Finding, _ time.Time, _ behaviour.Rules) (behaviour.Outcome, error) {
	r.findings = append(r.findings, f)
	return behaviour.OutcomeOpened, nil
}
func (r *reviewsSpy) PruneReviews(context.Context, time.Time, int) error { return nil }

func sighting() abuse.CodeLoadSighting {
	return abuse.CodeLoadSighting{
		Subject:   abuse.AppSubject{ProjectID: "p1", AppID: "a1", Name: "realtime-bridge"},
		Variables: []string{"NODE_OPTIONS", "BASH_ENV"},
	}
}

func TestCodeLoadReviews_RecordsAReviewRowWithTheOwnerAndNumbersOnly(t *testing.T) {
	spy := &reviewsSpy{}
	sink := newCodeLoadReviews(directoryStub{projects: map[string]behaviour.Subject{
		"p1": {OwnerID: "u1", OrgID: "o1", ProjectID: "p1", ProjectName: "vless-test", Tier: "free"},
	}}, spy, behaviour.Rules{MuteDays: 14, GrowthFactor: 2})
	sink.CodeLoadSeen(context.Background(), sighting())
	if len(spy.findings) != 1 {
		t.Fatalf("findings = %+v", spy.findings)
	}
	f := spy.findings[0]
	if f.OwnerID != "u1" || f.AppID != "a1" || f.AppName != "realtime-bridge" || f.ProjectName != "vless-test" || f.Tier != "free" || f.Signal != behaviour.SignalCodeInEnv {
		t.Fatalf("finding = %+v", f)
	}
	if f.Evidence["matches"] != 2 || !behaviour.ValidEvidence(f.Evidence) {
		t.Fatalf("evidence is the count of variables, nothing else: %+v", f.Evidence)
	}
}

func TestCodeLoadReviews_AnUnknownProjectOrAFailedLookupRecordsNothingAndDoesNotPanic(t *testing.T) {
	for name, dir := range map[string]directoryStub{
		"unknown project": {projects: map[string]behaviour.Subject{}},
		"lookup failed":   {err: errors.New("db")},
	} {
		spy := &reviewsSpy{}
		newCodeLoadReviews(dir, spy, behaviour.Rules{}).CodeLoadSeen(context.Background(), sighting())
		if len(spy.findings) != 0 {
			t.Errorf("%s: %+v", name, spy.findings)
		}
	}
}
