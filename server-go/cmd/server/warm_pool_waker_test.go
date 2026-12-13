package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"k8s.io/client-go/kubernetes/fake"
)

func instanceOf(project, status string, dbType domain.DatabaseType) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{
		ProjectID: project, Status: status, DBType: dbType, Namespace: "ns-" + project,
		Infra: domain.NewInfraNames(project), DeploymentMode: domain.ModeK8s,
	}
}

func TestServerlessProjects_AreTheActiveKubernetesPostgresDatabases(t *testing.T) {
	active := string(domain.StatusActive)
	noDatabase := instanceOf("e", active, domain.PostgreSQL)
	noDatabase.NoDatabase = true
	docker := instanceOf("f", active, domain.PostgreSQL)
	docker.DeploymentMode = domain.ModeDocker
	unnamed := instanceOf("g", active, domain.PostgreSQL)
	unnamed.Infra = domain.InfraNames{}
	instances := []*domain.DatabaseInstance{
		instanceOf("a", active, domain.PostgreSQL), instanceOf("b", "PAUSED", domain.PostgreSQL),
		instanceOf("c", active, domain.MySQL), nil, noDatabase, docker, unnamed,
		instanceOf("u", "UPGRADING", domain.PostgreSQL), instanceOf("r", "RESTORING", domain.PostgreSQL),
	}
	projects, err := serverlessProjects(func() ([]*domain.DatabaseInstance, error) { return instances, nil })(context.Background())
	if err != nil || len(projects.Active) != 1 {
		t.Fatalf("projects %+v, %v", projects, err)
	}
	if got := projects.Active[0]; got.ProjectID != "a" || got.Namespace != "ns-a" || got.Cluster != "a-postgres" || got.PublicService != "a-postgres-public" {
		t.Fatalf("project %+v", got)
	}
	if len(projects.Held) != 2 || projects.Held[0] != "u" || projects.Held[1] != "r" {
		t.Fatalf("held %v: a project passing through a status loses its route, a paused one keeps none", projects.Held)
	}
	failing := serverlessProjects(func() ([]*domain.DatabaseInstance, error) { return nil, errors.New("db down") })
	if _, err := failing(context.Background()); err == nil {
		t.Fatal("a failed read listed nothing silently")
	}
}

func TestServerless_BuildsTheSleepLoopAndTheWakerHandler(t *testing.T) {
	cfg := warmPoolConfig("k8s", features.ServerlessWarmPool)
	cfg.ServerlessIdleMinutes, cfg.PodNamespace = 30, "excalibase"
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	parts, err := buildWarmPool(cfg, (*pgstore.Store)(nil), kube, standingLeader{}, noAfterWake)
	if err != nil {
		t.Fatal(err)
	}
	waker, err := buildServerless(cfg, (*pgstore.Store)(nil), kube, parts, standingLeader{})
	if err != nil || waker.loop == nil || waker.handler == nil {
		t.Fatalf("waker %+v, %v", waker, err)
	}
}

func TestServerless_RefusesWhatItCannotRunOn(t *testing.T) {
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	good := warmPoolConfig("k8s", features.ServerlessWarmPool)
	good.ServerlessIdleMinutes, good.PodNamespace = 30, "excalibase"
	parts, err := buildWarmPool(good, (*pgstore.Store)(nil), kube, standingLeader{}, noAfterWake)
	if err != nil {
		t.Fatal(err)
	}
	noIdle := good
	noIdle.ServerlessIdleMinutes = 0
	if _, err := buildServerless(noIdle, (*pgstore.Store)(nil), kube, parts, standingLeader{}); err == nil {
		t.Error("no idle minutes was accepted")
	}
	noNamespace := good
	noNamespace.PodNamespace = ""
	if _, err := buildServerless(noNamespace, (*pgstore.Store)(nil), kube, parts, standingLeader{}); err == nil {
		t.Error("no namespace for the waker's account was accepted")
	}
	if _, err := buildServerless(good, (*pgstore.Store)(nil), k8s.NewMockClient(), parts, standingLeader{}); err == nil {
		t.Error("a client that cannot route a Service was accepted")
	}
}

// A route is held only for a status the project leaves by itself. A settled one
// (failed, deleting, waiting out a deletion, backups pending delete) would hold
// its NodePort for good, and the next project given that port could never sleep
// (review of PR 1011, second round).
func TestServerlessProjects_HoldsOnlyTheStatusesAProjectPassesThrough(t *testing.T) {
	passing := []string{"PROVISIONING", "PAUSING", "RESUMING", "RESTORING", "UPGRADING"}
	settled := []string{"FAILED", "DELETING", "PENDING_DELETION", "BACKUPS_PENDING_DELETE", "DELETED", "SUSPENDED"}
	var instances []*domain.DatabaseInstance
	for _, status := range append(append([]string{}, passing...), settled...) {
		instances = append(instances, instanceOf("p-"+status, status, domain.PostgreSQL))
	}
	projects, err := serverlessProjects(func() ([]*domain.DatabaseInstance, error) { return instances, nil })(context.Background())
	if err != nil || len(projects.Active) != 0 {
		t.Fatalf("projects %+v, %v", projects, err)
	}
	held := map[string]bool{}
	for _, id := range projects.Held {
		held[id] = true
	}
	for _, status := range passing {
		if !held["p-"+status] {
			t.Errorf("%s passes through: its route must be held", status)
		}
	}
	for _, status := range settled {
		if held["p-"+status] {
			t.Errorf("%s is settled: its route must be dropped, not held", status)
		}
	}
}
