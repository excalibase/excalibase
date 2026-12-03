package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-930: the engine record sync runs only where DocumentDB runs and the
// feature is on, on Kubernetes and on a single host alike.
func TestTheDocumentRecordSyncIsWantedOnlyWithDocumentDBAndTheFeature(t *testing.T) {
	for _, mode := range []string{"", "docker"} {
		for _, installed := range []bool{false, true} {
			for _, on := range []bool{false, true} {
				cfg := config.AppConfig{ProvisionerMode: mode, DocumentDBEnabled: installed}
				if on {
					cfg.DarkFeatures = []features.Feature{features.DocumentDBEngine}
				}
				if got, want := documentRecordSyncWanted(cfg), installed && on; got != want {
					t.Errorf("mode %q installed %v feature %v: wanted = %v", mode, installed, on, got)
				}
			}
		}
	}
}
