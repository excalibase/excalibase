package handler

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// containerSources is project A (proj_live, and orders_db in a namespace of its own) and project B (billing_db).
func containerSources(t *testing.T, on bool) apphost.ProjectFacts {
	t.Helper()
	instances := fakestore.NewInstances()
	containers := fakestore.NewProjects()
	add := func(containerID, id, name, status string) {
		inst := &domain.DatabaseInstance{ProjectID: id, OrgID: "org1", DatabaseName: name, Status: status}
		instances.Items[id] = inst
		if err := containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
			return w.InsertDatabase(context.Background(), inst, containerID)
		}); err != nil {
			t.Fatal(err)
		}
	}
	container := func() string {
		project := &domain.Project{OrgID: "org1", Name: "p"}
		if err := containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
			return w.CreateProject(context.Background(), project)
		}); err != nil {
			t.Fatal(err)
		}
		return project.ID
	}
	a, b := container(), container()
	add(a, "proj_live", "storefront_db", "ACTIVE")
	add(a, "proj_second", "orders_db", "ACTIVE")
	add(a, "proj_building", "later_db", domain.StatusProvisioning)
	add(b, "proj_b", "billing_db", "ACTIVE")
	flags := features.NewStatic()
	if on {
		flags = features.NewStatic(features.MultiDatabase)
	}
	return NewContainerSourceLookup(instances, nil, service.NewAppDatabases(instances, containers, flags))
}

func TestContainerSourceLookup(t *testing.T) {
	cases := []struct {
		name      string
		on        bool
		projectID string
		source    string
		want      bool
	}{
		{"the project's own database", false, "proj_live", "storefront_db", true},
		{"a second database while the flag is off", false, "proj_live", "orders_db", false},
		{"a second database with the flag on", true, "proj_live", "orders_db", true},
		{"a second database still being built", true, "proj_live", "later_db", false},
		{"another project's database", true, "proj_live", "billing_db", false},
		{"project B naming A's second database", true, "proj_b", "orders_db", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := containerSources(t, tc.on).HasSource(tc.projectID, apphost.SourceDatabase, tc.source)
			if err != nil {
				t.Fatalf("HasSource: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
