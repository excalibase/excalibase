package main

import (
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// A single host has no per-database disk to watch, and a server without Kubernetes none at all.
func TestTheDiskGuardStartsOnlyWithAClusterToWatch(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	stopped := 0
	stop := withDiskGuard(func() { stopped++ }, config.AppConfig{ProvisionerMode: singleHostMode}, nil, k8s.NewMockClient(), nil, alerts, nil)
	stop()
	if stopped != 1 {
		t.Fatalf("the metrics loop was stopped %d times", stopped)
	}
	startDiskGuard(config.AppConfig{}, nil, nil, nil, alerts, nil)()
}

// The operator's off switch reaches the guard that is started.
func TestTheDiskGuardIsSwitchedOffByTheEnvironment(t *testing.T) {
	for value, off := range map[string]bool{"": false, "true": false, "false": true} {
		t.Setenv("EXCALIBASE_DISK_GUARD_ENABLED", value)
		guard := newDiskGuard(config.AppConfig{}, nil, nil, service.NewAlertingService(t.TempDir()), nil)
		if guard.SwitchedOff() != off {
			t.Errorf("%q: switched off = %v", value, guard.SwitchedOff())
		}
	}
}

// The chart passes its value on: on unless an operator sets diskGuard.enabled to false.
func TestTheChartPassesTheDiskGuardSwitch(t *testing.T) {
	deployment, err := os.ReadFile("../../../charts/provisioning/templates/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := "- name: EXCALIBASE_DISK_GUARD_ENABLED\n              value: {{ ne (dig \"enabled\" true (.Values.diskGuard | default dict)) false | quote }}\n"
	if !strings.Contains(string(deployment), want) {
		t.Fatal("deployment.yaml does not pass diskGuard.enabled to provisioning")
	}
}
