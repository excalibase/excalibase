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

// containerWithTwoDatabases is one project container holding proj-first1 ("shop") and proj-second1 ("orders"),
// each in a scope of its own.
func containerWithTwoDatabases(t *testing.T) bothStores {
	t.Helper()
	stores := bothStores{fakestore.NewInstances(), fakestore.NewProjects()}
	project := &domain.Project{OrgID: "org1", Name: "shop"}
	ctx := context.Background()
	err := stores.Projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		for id, name := range map[string]string{"proj-first1": "shop", "proj-second1": "orders"} {
			inst := &domain.DatabaseInstance{ProjectID: id, OrgID: "org1", DatabaseName: name, Namespace: "ctr-" + id}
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
	return stores
}

func TestAppsAreGivenTheContainerDatabasesOfThePlatformStore(t *testing.T) {
	stores := containerWithTwoDatabases(t)
	ctx := context.Background()
	cfg := config.AppConfig{DarkFeatures: []features.Feature{features.MultiDatabase}}
	found, err := appDatabasesFor(cfg, stores).Find(ctx, "proj-first1", "orders")
	if err != nil || found == nil || found.ProjectID != "proj-second1" {
		t.Errorf("an app of the container was not given its second database: %+v, %v", found, err)
	}
	if found, _ := appDatabasesFor(config.AppConfig{}, stores).Find(ctx, "proj-first1", "orders"); found != nil {
		t.Errorf("flag off: an app was given a second database: %+v", found)
	}
}

func TestSingleHostProjectNetworksTakeTheContainerDatabasesOfThePlatformStore(t *testing.T) {
	stores := containerWithTwoDatabases(t)
	cfg := config.AppConfig{DarkFeatures: []features.Feature{features.MultiDatabase}}
	databases := singleHostAppOptions(cfg, []byte("probe"), false, stores).ContainerDatabases
	if databases == nil {
		t.Fatal("a single host's project networks are not given the container's other databases")
	}
	others, err := databases.OtherDatabasesOf(context.Background(), "proj-first1")
	if err != nil || len(others) != 1 || others[0] != "ctr-proj-second1" {
		t.Errorf("the project network takes %v (%v), want the second database's container", others, err)
	}
	off := singleHostAppOptions(config.AppConfig{}, []byte("probe"), false, stores).ContainerDatabases
	if others, err := off.OtherDatabasesOf(context.Background(), "proj-first1"); err != nil || len(others) != 0 {
		t.Errorf("flag off: the project network takes %v (%v)", others, err)
	}
}
