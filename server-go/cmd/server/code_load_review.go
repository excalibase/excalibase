package main

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
)

const (
	// maxReviewsInFlight bounds the lookups and writes a flood of refused requests can start; the rest are dropped.
	maxReviewsInFlight = 4
	codeLoadReviewTime = 5 * time.Second
)

// projectDirectory reads one project with its org, owner and tier.
type projectDirectory interface {
	ProjectSubject(ctx context.Context, projectID string) (behaviour.Subject, bool, error)
}

// codeLoadTables is what the sink needs from the platform store.
type codeLoadTables interface {
	projectDirectory
	behaviour.Reviews
}

// codeLoadReviews turns a refused environment into a review row, so a person
// sees who tried it (EXC-844). It runs off the request with its own timeout and
// a cap on how many run at once: the refusal stands, and answers at once, whether or not this works.
type codeLoadReviews struct {
	projects projectDirectory
	reviews  behaviour.Reviews
	rules    behaviour.Rules
	slots    chan struct{}
	running  sync.WaitGroup
}

func newCodeLoadReviews(projects projectDirectory, reviews behaviour.Reviews, rules behaviour.Rules) *codeLoadReviews {
	return &codeLoadReviews{projects: projects, reviews: reviews, rules: rules, slots: make(chan struct{}, maxReviewsInFlight)}
}

// Wait returns once every started review is written; tests use it.
func (c *codeLoadReviews) Wait() { c.running.Wait() }

func (c *codeLoadReviews) CodeLoadSeen(_ context.Context, sighting abuse.CodeLoadSighting) {
	select {
	case c.slots <- struct{}{}:
	default:
		log.Printf("code-in-env review: too many in flight, one dropped for project %s", sighting.Subject.ProjectID)
		return
	}
	c.running.Add(1)
	go func() {
		defer c.running.Done()
		defer func() { <-c.slots }()
		ctx, cancel := context.WithTimeout(context.Background(), codeLoadReviewTime)
		defer cancel()
		c.record(ctx, sighting)
	}()
}

func (c *codeLoadReviews) record(ctx context.Context, sighting abuse.CodeLoadSighting) {
	subject, found, err := c.projects.ProjectSubject(ctx, sighting.Subject.ProjectID)
	if err != nil {
		log.Printf("ERROR: code-in-env review: project lookup: %v", err)
		return
	}
	if !found {
		log.Printf("ERROR: code-in-env review: project %s is not in the directory", sighting.Subject.ProjectID)
		return
	}
	// A refused create has a new app id on every try and no app behind it: judge it on the owner.
	if sighting.Subject.Surface != "create" {
		subject.AppID, subject.AppName = sighting.Subject.AppID, sighting.Subject.Name
	}
	finding := behaviour.Finding{
		Subject: subject, Signal: behaviour.SignalCodeInEnv, Magnitude: float64(len(sighting.Variables)),
		Evidence: map[string]float64{"matches": float64(len(sighting.Variables))},
	}
	if _, err := c.reviews.RecordFinding(ctx, finding, time.Now(), c.rules); err != nil {
		log.Printf("ERROR: code-in-env review: record: %v", err)
	}
}
