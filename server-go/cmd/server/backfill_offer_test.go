package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-973: advice offers the batched backfill exactly while FEATURE_BACKFILL is on.
func TestBackfillIsOfferedOnlyWhileItsFeatureIsOn(t *testing.T) {
	if backfillOffered(config.AppConfig{})() {
		t.Error("offered with the feature off")
	}
	if !backfillOffered(config.AppConfig{DarkFeatures: []features.Feature{features.Backfill}})() {
		t.Error("not offered with the feature on")
	}
}
