package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// EXC-930: the engine record sync runs only where DocumentDB runs, on Kubernetes and on a single host alike.
func TestTheDocumentRecordSyncIsWantedOnlyWithDocumentDB(t *testing.T) {
	for _, mode := range []string{"", "docker"} {
		for _, installed := range []bool{false, true} {
			cfg := config.AppConfig{ProvisionerMode: mode, DocumentDBEnabled: installed}
			if got := documentRecordSyncWanted(cfg); got != installed {
				t.Errorf("mode %q installed %v: wanted = %v", mode, installed, got)
			}
		}
	}
}
