package provisioner

import (
	"os"
	"testing"

	"sigs.k8s.io/yaml"
)

// EXC-1362: helm waits for the watcher to be ready before a new database is ready, so the
// first "ready" must be seen within a second or two. Asking more often must not make a
// running watcher unready any sooner than before (30 s of answers that say no).
func TestWatcherReadinessIsAskedOftenAndGivesUpNoSooner(t *testing.T) {
	raw, err := os.ReadFile("../../charts/excalibase-watcher-go/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Readiness struct {
			InitialDelaySeconds int `json:"initialDelaySeconds"`
			PeriodSeconds       int `json:"periodSeconds"`
			FailureThreshold    int `json:"failureThreshold"`
		} `json:"readinessProbe"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	probe := values.Readiness
	if probe.PeriodSeconds < 1 || probe.PeriodSeconds > 2 || probe.InitialDelaySeconds > 1 {
		t.Errorf("first asked after %d s and then every %d s, want at most 1 s and then every 1 to 2 s",
			probe.InitialDelaySeconds, probe.PeriodSeconds)
	}
	if tolerated := probe.PeriodSeconds * probe.FailureThreshold; tolerated < 30 {
		t.Errorf("a running watcher is unready after %d s of failures, want no sooner than 30 s", tolerated)
	}
}
