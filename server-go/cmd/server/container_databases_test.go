package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func addToUnknownContainer(svc *service.ProvisioningService) error {
	_, err := svc.AddContainerDatabase(context.Background(), "prj-aaaaaaaaaaaa", "u-1",
		domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "17"})
	return err
}

// bothStores is a platform store that holds containers, as the Postgres store does.
type bothStores struct {
	*fakestore.Instances
	*fakestore.Projects
}

func TestProvisioningIsGivenTheContainerStore(t *testing.T) {
	without := newProvisioningService(fakestore.NewInstances(), nil, nil)
	if err := addToUnknownContainer(without); errors.Is(err, service.ErrProjectNotFound) || err == nil {
		t.Fatalf("a store without containers: %v, want the add refused before any lookup", err)
	}

	with := newProvisioningService(bothStores{fakestore.NewInstances(), fakestore.NewProjects()}, nil, nil)
	if err := addToUnknownContainer(with); !errors.Is(err, service.ErrProjectNotFound) {
		t.Fatalf("a store with containers: %v, want the unknown container not found", err)
	}
}
