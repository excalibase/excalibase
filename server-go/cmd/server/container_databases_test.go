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

func TestProvisioningIsGivenTheContainerStore(t *testing.T) {
	svc := service.NewProvisioningService(fakestore.NewInstances(), nil, nil)
	if containerStoreFor(fakestore.NewInstances(), svc) != nil {
		t.Fatal("a store without containers was wired as one")
	}
	if containerStoreFor(fakestore.NewProjects(), nil) != nil {
		t.Fatal("containers were offered with no provisioning service to add databases to them")
	}
	if err := addToUnknownContainer(svc); errors.Is(err, service.ErrProjectNotFound) || err == nil {
		t.Fatalf("without a container store: %v, want the add refused before any lookup", err)
	}

	if containerStoreFor(fakestore.NewProjects(), svc) == nil {
		t.Fatal("the container store was not wired")
	}
	if err := addToUnknownContainer(svc); !errors.Is(err, service.ErrProjectNotFound) {
		t.Fatalf("with a container store: %v, want the unknown container not found", err)
	}
}
