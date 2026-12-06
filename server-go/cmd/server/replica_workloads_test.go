package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// replicaContainers holds one project with a read replica in it and one with a primary, both org A's.
func replicaContainers(t *testing.T) (containers *fakestore.Projects, withReplica, withPrimary string) {
	t.Helper()
	containers = fakestore.NewProjects()
	ctx := context.Background()
	home, other := &domain.Project{OrgID: matrixOrgA, OwnerID: "u-1", Name: "replicas", Namespace: "ns-r", Status: domain.ProjectActive},
		&domain.Project{OrgID: matrixOrgA, OwnerID: "u-1", Name: "primaries", Namespace: "ns-p", Status: domain.ProjectActive}
	err := containers.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		for _, container := range []*domain.Project{home, other} {
			if err := w.CreateProject(ctx, container); err != nil {
				return err
			}
		}
		if err := w.InsertDatabase(ctx, &domain.DatabaseInstance{ProjectID: "proj-primary-db", OrgID: matrixOrgA, Status: "ACTIVE"}, other.ID); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, &domain.DatabaseInstance{ProjectID: "proj-replica-db", OrgID: matrixOrgA, Status: "ACTIVE",
			Kind: domain.KindReadReplica, SourceProjectID: "proj-primary-db"}, home.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	return containers, home.ID, other.ID
}

// EXC-956: through the real router, nothing is deployed into a read replica's project, by its database id or by
// the id of the project holding it, on every route that places a workload.
func TestNoWorkloadReachesAReadReplicasProject(t *testing.T) {
	var withReplica, withPrimary string
	harness, principals := policyRouterTweaked(t, func(inst *domain.DatabaseInstance) {
		inst.Kind, inst.SourceProjectID = domain.KindReadReplica, matrixProjectB
	}, func(deps *handlerDeps) {
		var containers *fakestore.Projects
		containers, withReplica, withPrimary = replicaContainers(t)
		deps.containerFinder, deps.containerReplicas = containers, containers
	})
	admin := tokenOf(t, principals, "orgAdmin")
	for _, route := range []struct{ method, tail string }{
		{http.MethodPost, "/apps/"},
		{http.MethodPost, "/sites/"},
		{http.MethodPost, "/functions/"},
		{http.MethodPost, "/functions/fn-1/invoke"},
		{http.MethodPut, "/functions/egress"},
		{http.MethodPost, "/app-templates/tpl-1/deploy"},
	} {
		for name, project := range map[string]string{"database id": matrixProjectA, "project id": withReplica} {
			if code, body := harness.request(route.method, "/api/projects/"+project+route.tail, admin); code != http.StatusConflict {
				t.Errorf("%s %s by %s: %d %s, want 409", route.method, route.tail, name, code, body)
			}
		}
		if code, body := harness.request(route.method, "/api/projects/"+withPrimary+route.tail, admin); code == http.StatusConflict {
			t.Errorf("%s %s into a project with a primary: refused as a replica's: %s", route.method, route.tail, body)
		}
	}
	// Reads and deletes still reach the handler, so what predates a replica can be listed and removed.
	for _, project := range []string{matrixProjectA, withReplica} {
		if code, body := harness.request(http.MethodGet, "/api/projects/"+project+"/apps/", admin); code == http.StatusConflict {
			t.Errorf("a read of %s was refused: %s", project, body)
		}
		if code, body := harness.request(http.MethodDelete, "/api/projects/"+project+"/apps/app-1", admin); code == http.StatusConflict {
			t.Errorf("a delete in %s was refused: %s", project, body)
		}
	}
}
