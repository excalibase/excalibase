package main

import (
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
