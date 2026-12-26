package main

import (
	"context"
	"database/sql"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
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
	t.Setenv("SERVERLESS_WAKER_INGRESS", "cilium")
	cfg := warmPoolConfig("k8s")
	cfg.ServerlessIdleMinutes, cfg.PodNamespace = 30, "excalibase"
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	parts, err := buildWarmPool(cfg, (*pgstore.Store)(nil), kube, standingLeader{}, noAfterWake)
	if err != nil {
		t.Fatal(err)
	}
	waker, err := buildServerless(cfg, (*pgstore.Store)(nil), kube, parts, standingLeader{}, noKeep)
	if err != nil || waker.loop == nil || waker.handler == nil {
		t.Fatalf("waker %+v, %v", waker, err)
	}
}

func TestServerless_RefusesWhatItCannotRunOn(t *testing.T) {
	t.Setenv("SERVERLESS_WAKER_INGRESS", "cilium")
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	good := warmPoolConfig("k8s")
	good.ServerlessIdleMinutes, good.PodNamespace = 30, "excalibase"
	parts, err := buildWarmPool(good, (*pgstore.Store)(nil), kube, standingLeader{}, noAfterWake)
	if err != nil {
		t.Fatal(err)
	}
	noIdle := good
	noIdle.ServerlessIdleMinutes = 0
	if _, err := buildServerless(noIdle, (*pgstore.Store)(nil), kube, parts, standingLeader{}, noKeep); err == nil {
		t.Error("no idle minutes was accepted")
	}
	noNamespace := good
	noNamespace.PodNamespace = ""
	if _, err := buildServerless(noNamespace, (*pgstore.Store)(nil), kube, parts, standingLeader{}, noKeep); err == nil {
		t.Error("no namespace for the waker's account was accepted")
	}
	if _, err := buildServerless(good, (*pgstore.Store)(nil), k8s.NewMockClient(), parts, standingLeader{}, noKeep); err == nil {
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

// A database is put to sleep only where a waker can be reached: the chart tells
// provisioning how clients reach it (SERVERLESS_WAKER_INGRESS). Without that the
// sleep loop stays off, the waker's handler is not served and nothing is routed
// to a waker no client can reach (review of PR 1012, second round).
func TestServerless_StaysOffWithoutAWayToReachTheWaker(t *testing.T) {
	t.Setenv("SERVERLESS_WAKER_INGRESS", "cilium")
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	good := warmPoolConfig("k8s")
	good.ServerlessIdleMinutes, good.PodNamespace = 30, "excalibase"
	parts, err := buildWarmPool(good, (*pgstore.Store)(nil), kube, standingLeader{}, noAfterWake)
	if err != nil {
		t.Fatal(err)
	}
	for _, unset := range []string{"", "nginx", "all", "cidrs"} {
		// A nil client would be refused by buildServerless: only the check can return nil, nil.
		waker, err := serverlessIfReachable(good, unset, (*pgstore.Store)(nil), nil, parts, standingLeader{}, noKeep)
		if waker != nil || err != nil {
			t.Errorf("ingress %q: waker %+v, %v: the sleep must stay off without a way to reach the waker", unset, waker, err)
		}
	}
	// Only Cilium enables the sleep: a CIDR list cannot tell clients from pods
	// behind kube-proxy's masquerading, so "cidrs" names no way in (review of PR 1012, third round).
	for _, how := range []string{"cilium"} {
		waker, err := serverlessIfReachable(good, how, (*pgstore.Store)(nil), kube, parts, standingLeader{}, noKeep)
		if err != nil || waker == nil || waker.loop == nil || waker.handler == nil {
			t.Errorf("ingress %q: waker %+v, %v: a way in is named, the sleep must be built", how, waker, err)
		}
	}
}

func noKeep(context.Context, warmpool.Database) (string, error) { return "", nil }

// keepStore is a platform store with one project and no replicas or apps.
type keepStore struct{ storage.PlatformStore }

func (keepStore) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	return &domain.DatabaseInstance{ProjectID: id}, nil
}
func (keepStore) FindReplicasOf(string) ([]*domain.DatabaseInstance, error) { return nil, nil }
func (keepStore) DB() *sql.DB                                               { return nil }

// A function deployed after the boot is seen: the rule reads the store the
// deploys write to.
func TestKeepAwakeRuleSeesAFunctionDeployedAfterTheBoot(t *testing.T) {
	functions := edgefn.NewFunctionStore(t.TempDir())
	keep, err := keepAwakeRule(warmPoolConfig("k8s"), keepStore{}, functions)
	if err != nil {
		t.Fatal(err)
	}
	if err := functions.Save(&edgefn.Function{ID: "hello", ProjectID: "p1", Name: "hello", Files: []edgefn.File{{Path: "index.ts", Content: "export default () => new Response()"}}}); err != nil {
		t.Fatal(err)
	}
	reason, err := keep(context.Background(), warmpool.Database{ProjectID: "p1"})
	if err != nil || reason != service.KeepAwakeFunction {
		t.Fatalf("reason %q, %v", reason, err)
	}
}
