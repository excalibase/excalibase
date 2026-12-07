package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func addToUnknownContainer(svc *service.ProvisioningService) error {
	_, err := svc.AddContainerDatabase(context.Background(), "prj-aaaaaaaaaaaa", "u-1",
		domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "17"})
	return err
}

// The platform store main builds holds containers, so newProvisioningService gives them to provisioning;
// without them every delete over that store is refused.
var _ storage.ProjectWriteStore = (*pgstore.Store)(nil)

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

// The Postgres store main gives apps is a container reader, so a second database can reach an app.
var _ service.ContainerDatabaseReader = (*pgstore.Store)(nil)

func TestAppsAreGivenTheContainerDatabasesOfThePlatformStore(t *testing.T) {
	stores := bothStores{fakestore.NewInstances(), fakestore.NewProjects()}
	project := &domain.Project{OrgID: "org1", Name: "shop"}
	ctx := context.Background()
	err := stores.Projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		for id, name := range map[string]string{"proj-first1": "shop", "proj-second1": "orders"} {
			inst := &domain.DatabaseInstance{ProjectID: id, OrgID: "org1", DatabaseName: name}
			stores.Instances.Items[id] = inst
			if err := w.InsertDatabase(ctx, inst, project.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.AppConfig{DarkFeatures: []features.Feature{features.MultiDatabase}}
	found, err := appDatabasesFor(cfg, stores).Find(ctx, "proj-first1", "orders")
	if err != nil || found == nil || found.ProjectID != "proj-second1" {
		t.Errorf("an app of the container was not given its second database: %+v, %v", found, err)
	}
	if found, _ := appDatabasesFor(config.AppConfig{}, stores).Find(ctx, "proj-first1", "orders"); found != nil {
		t.Errorf("flag off: an app was given a second database: %+v", found)
	}
}
