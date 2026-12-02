package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
)

type projectsStub struct {
	subject behaviour.Subject
	found   bool
	err     error
	mu      sync.Mutex
	asked   []string
	block   chan struct{}
}

func (p *projectsStub) ProjectSubject(_ context.Context, id string) (behaviour.Subject, bool, error) {
	p.mu.Lock()
	p.asked = append(p.asked, id)
	p.mu.Unlock()
	if p.block != nil {
		<-p.block
	}
	return p.subject, p.found, p.err
}

type reviewsSpy struct {
	mu       sync.Mutex
	findings []behaviour.Finding
}

func (r *reviewsSpy) RecordFinding(_ context.Context, f behaviour.Finding, _ time.Time, _ behaviour.Rules) (behaviour.Outcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.findings = append(r.findings, f)
	return behaviour.OutcomeOpened, nil
}
func (r *reviewsSpy) PruneReviews(context.Context, time.Time, int) error { return nil }

func (r *reviewsSpy) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.findings)
}

func sighting(surface string) abuse.CodeLoadSighting {
	return abuse.CodeLoadSighting{
		Subject:   abuse.AppSubject{ProjectID: "p1", AppID: "a1", Name: "realtime-bridge", Surface: surface},
		Variables: []string{"NODE_OPTIONS", "BASH_ENV"},
	}
}

var vlessProject = behaviour.Subject{OwnerID: "u1", OrgID: "o1", ProjectID: "p1", ProjectName: "vless-test", Tier: "free"}

func TestCodeLoadReviews_RecordsAReviewRowWithTheOwnerAndNumbersOnly(t *testing.T) {
	spy := &reviewsSpy{}
	sink := newCodeLoadReviews(&projectsStub{subject: vlessProject, found: true}, spy, behaviour.Rules{MuteDays: 14, GrowthFactor: 2})
	sink.CodeLoadSeen(context.Background(), sighting("deploy"))
	sink.Wait()
	if spy.count() != 1 {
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

// A refused create has a fresh app id every time; keyed on it, each try would open a new row.
func TestCodeLoadReviews_ARefusedCreateIsOneRowPerOwnerNotPerTry(t *testing.T) {
	spy := &reviewsSpy{}
	sink := newCodeLoadReviews(&projectsStub{subject: vlessProject, found: true}, spy, behaviour.Rules{})
	sink.CodeLoadSeen(context.Background(), sighting("create"))
	sink.Wait()
	if f := spy.findings[0]; f.AppID != "" || f.AppName != "" || f.ProjectID != "p1" {
		t.Fatalf("a create is judged on the owner and project, not on an app that never existed: %+v", f)
	}
}

func TestCodeLoadReviews_ReadsOnlyTheOneProject(t *testing.T) {
	projects := &projectsStub{subject: vlessProject, found: true}
	sink := newCodeLoadReviews(projects, &reviewsSpy{}, behaviour.Rules{})
	sink.CodeLoadSeen(context.Background(), sighting("deploy"))
	sink.Wait()
	if len(projects.asked) != 1 || projects.asked[0] != "p1" {
		t.Fatalf("asked %v", projects.asked)
	}
}

func TestCodeLoadReviews_AnUnknownProjectOrAFailedLookupRecordsNothing(t *testing.T) {
	for name, projects := range map[string]*projectsStub{
		"unknown project": {found: false},
		"lookup failed":   {err: errors.New("db")},
	} {
		spy := &reviewsSpy{}
		sink := newCodeLoadReviews(projects, spy, behaviour.Rules{})
		sink.CodeLoadSeen(context.Background(), sighting("deploy"))
		sink.Wait()
		if spy.count() != 0 {
			t.Errorf("%s: %+v", name, spy.findings)
		}
	}
}

// The refusal answers at once: the sink runs off the request, and a flood is dropped rather than queued.
func TestCodeLoadReviews_NeverBlocksTheRequestAndDropsAFlood(t *testing.T) {
	release := make(chan struct{})
	projects := &projectsStub{subject: vlessProject, found: true, block: release}
	sink := newCodeLoadReviews(projects, &reviewsSpy{}, behaviour.Rules{})
	done := make(chan struct{})
	go func() {
		for i := 0; i < maxReviewsInFlight*10; i++ {
			sink.CodeLoadSeen(context.Background(), sighting("deploy"))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the sink blocked the caller")
	}
	close(release)
	sink.Wait()
	if len(projects.asked) > maxReviewsInFlight {
		t.Fatalf("%d lookups for a flood, cap is %d in flight", len(projects.asked), maxReviewsInFlight)
	}
}
