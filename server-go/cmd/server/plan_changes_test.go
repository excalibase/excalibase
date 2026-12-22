package main

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1086: a picked time is only kept if the runner is started with the server.
func TestPlannedPlanChangesStartWithTheCopiesReconciler(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mock := k8s.NewMockClient()
	svc := service.NewProvisioningService(store, provisioner.NewFactory(), mock)

	startCopiesReconciler(config.AppConfig{}, nil, store, mock, svc)()
	if !strings.Contains(logged.String(), "Planned plan changes started") {
		t.Errorf("not started: %s", logged.String())
	}
	logged.Reset()
	startCopiesReconciler(config.AppConfig{ProvisionerMode: singleHostMode}, nil, store, mock, svc)()
	if strings.Contains(logged.String(), "Planned plan changes started") {
		t.Error("a single host has no plan changes")
	}
}
