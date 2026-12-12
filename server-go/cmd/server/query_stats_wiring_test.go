package main

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// EXC-673: a single host's new Postgres projects carry statistics.
func TestSingleHostPostgresCarriesQueryStats(t *testing.T) {
	if !newDockerPostgres(config.AppConfig{ProvisionerMode: "docker"}, nil).QueryStatsOn() {
		t.Error("a new single-host Postgres project carries no query stats")
	}
}

// A copy restored on a single host carries statistics too.
func TestSingleHostRestoresCarryQueryStats(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatalf("read the wiring source: %v", err)
	}
	if !strings.Contains(string(body), "dockerAdapter.SetQueryStats(true)") {
		t.Error("the single-host backup adapter never turns query stats on")
	}
}
