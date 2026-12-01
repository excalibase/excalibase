package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
)

// codeLoadReviews turns a refused environment into a review row, so a person
// sees who tried it (EXC-844). The refusal stands whether or not this works.
type codeLoadReviews struct {
	directory behaviour.Directory
	reviews   behaviour.Reviews
	rules     behaviour.Rules
}

func newCodeLoadReviews(directory behaviour.Directory, reviews behaviour.Reviews, rules behaviour.Rules) *codeLoadReviews {
	return &codeLoadReviews{directory: directory, reviews: reviews, rules: rules}
}

func (c *codeLoadReviews) CodeLoadSeen(ctx context.Context, sighting abuse.CodeLoadSighting) {
	_, projects, err := c.directory.ReviewDirectory(ctx)
	if err != nil {
		log.Printf("ERROR: code-in-env review: directory: %v", err)
		return
	}
	subject, known := projects[sighting.Subject.ProjectID]
	if !known {
		log.Printf("ERROR: code-in-env review: project %s is not in the directory", sighting.Subject.ProjectID)
		return
	}
	subject.AppID, subject.AppName = sighting.Subject.AppID, sighting.Subject.Name
	finding := behaviour.Finding{
		Subject: subject, Signal: behaviour.SignalCodeInEnv, Magnitude: float64(len(sighting.Variables)),
		Evidence: map[string]float64{"matches": float64(len(sighting.Variables))},
	}
	if _, err := c.reviews.RecordFinding(ctx, finding, time.Now(), c.rules); err != nil {
		log.Printf("ERROR: code-in-env review: record: %v", err)
	}
}
