package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The cutover is one switch: with it on the due-work dispatcher runs the work
// and the old sweeps stay off, with it off the old sweeps run as they did.
func TestTheCutoverSwitchesTheLegacySweepsOffAndTheDispatcherOn(t *testing.T) {
	cases := []struct {
		name                          string
		cfg                           config.AppConfig
		legacyFunctions, legacyBackup bool
	}{
		{"off", config.AppConfig{SchedulerEnabled: true}, true, true},
		{"on", config.AppConfig{SchedulerEnabled: true, DueWorkEnabled: true}, false, false},
		{"scheduler disabled", config.AppConfig{}, false, true},
	}
	for _, c := range cases {
		if got := legacyFunctionSweepRuns(c.cfg); got != c.legacyFunctions {
			t.Errorf("%s: legacy function sweep runs = %v, want %v", c.name, got, c.legacyFunctions)
		}
		if got := legacyBackupCronRuns(c.cfg); got != c.legacyBackup {
			t.Errorf("%s: legacy backup cron runs = %v, want %v", c.name, got, c.legacyBackup)
		}
	}
}

// EXC-1169: a due-work row naming an unpromoted read replica waits instead of
// opening its database; after the promotion it is swept.
func TestDueWorkLeavesAnUnpromotedReadReplicaAlone(t *testing.T) {
	instances, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, inst := range []*domain.DatabaseInstance{
		{ProjectID: "proj_replica", Status: "ACTIVE", Kind: domain.KindReadReplica, SourceProjectID: "proj_source"},
		{ProjectID: "proj_promoted", Status: "ACTIVE", Kind: domain.KindPrimary},
	} {
		if err := instances.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	state := projectStateOf(instances)
	for projectID, want := range map[string]duework.ProjectState{
		"proj_replica": duework.ProjectPaused, "proj_promoted": duework.ProjectServable,
	} {
		if got, err := state(context.Background(), projectID); err != nil || got != want {
			t.Errorf("%s: state %v err %v, want %v", projectID, got, err, want)
		}
	}
}
