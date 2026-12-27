package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Without this a grown MySQL database never waits for its copies again.
func TestTheCopiesReconcilerTendsFillingDatabases(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewProvisioningService(store, nil, nil)
	got := copiesReconcilerConfig(store, nil, svc)
	if got.Filling != service.CopiesTender(svc) {
		t.Errorf("Filling = %v, want the provisioning service", got.Filling)
	}
}
