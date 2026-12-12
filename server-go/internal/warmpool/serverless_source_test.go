package warmpool

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

type publicServices map[string]k8s.PublicDBRoute

func (p publicServices) PublicDBServiceRoute(_ context.Context, namespace, service string) (k8s.PublicDBRoute, error) {
	return p[namespace+"/"+service], nil
}

func project(id string) ServerlessProject {
	return ServerlessProject{ProjectID: id, Namespace: "ns-" + id, Cluster: id + "-postgres", PublicService: id + "-postgres-public"}
}

func newServerlessSource(t *testing.T, clusters clusterMap, services publicServices, projects ...ServerlessProject) *KubeServerless {
	t.Helper()
	source, err := NewKubeServerless(func(context.Context) (ServerlessProjects, error) { return ServerlessProjects{Active: projects}, nil }, clusters, services)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func TestKubeServerless_ListsAwakeAndAsleepServerlessDatabasesWithAPublicPort(t *testing.T) {
	clusters := clusterMap{
		"ns-a/a-postgres": sourceCluster("a", true, nil),
		"ns-b/b-postgres": sourceCluster("b", true, asleepAnnotations("b")),
		"ns-c/c-postgres": sourceCluster("c", false, nil),
		"ns-e/e-postgres": sourceCluster("e", true, nil),
	}
	services := publicServices{
		"ns-a/a-postgres-public": {Exists: true, Port: 30001},
		"ns-b/b-postgres-public": {Exists: true, Port: 30002, WakerNode: "node-1"},
		"ns-c/c-postgres-public": {Exists: true, Port: 30003},
	}
	list, err := newServerlessSource(t, clusters, services, project("a"), project("b"), project("c"), project("d"), project("e")).Serverless(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dbs := list.DBs
	// d's Cluster cannot be read: skipped, not dropped. e has no public port: neither.
	if len(list.Skipped) != 1 || !list.Skipped["d"] {
		t.Fatalf("skipped %v", list.Skipped)
	}
	if len(dbs) != 2 {
		t.Fatalf("dbs %+v", dbs)
	}
	a, b := dbs[0], dbs[1]
	if a.DB.ProjectID != "a" || a.Asleep || a.Port != 30001 || a.Service != "a-postgres-public" || a.DB.Pod != "a-postgres-1" || a.DB.Sold.CPUMilli != 500 {
		t.Fatalf("a %+v", a)
	}
	if b.DB.ProjectID != "b" || !b.Asleep || b.WakerNode != "node-1" {
		t.Fatalf("b %+v", b)
	}
}

// A database whose Cluster cannot be read is left out, not guessed.
func TestKubeServerless_LeavesOutWhatCannotBeRead(t *testing.T) {
	twoInstances := sourceCluster("b", true, nil)
	_ = unstructured.SetNestedField(twoInstances.Object, int64(2), "spec", "instances")
	clusters := clusterMap{"ns-b/b-postgres": twoInstances}
	services := publicServices{"ns-a/a-postgres-public": {Exists: true, Port: 30001}, "ns-b/b-postgres-public": {Exists: true, Port: 30002}}
	list, err := newServerlessSource(t, clusters, services, project("a"), project("b")).Serverless(context.Background())
	if err != nil || len(list.DBs) != 0 || !list.Skipped["a"] || !list.Skipped["b"] {
		t.Fatalf("list %+v, %v", list, err)
	}
}

func TestKubeServerless_FailsWhenTheProjectsCannotBeListed(t *testing.T) {
	source, _ := NewKubeServerless(func(context.Context) (ServerlessProjects, error) { return ServerlessProjects{}, errors.New("db down") }, clusterMap{}, publicServices{})
	if _, err := source.Serverless(context.Background()); err == nil {
		t.Fatal("no error")
	}
}

// A project the control plane holds in a status that will change is skipped,
// never listed and never dropped.
func TestKubeServerless_ANotActiveProjectIsSkippedNotDropped(t *testing.T) {
	source, err := NewKubeServerless(func(context.Context) (ServerlessProjects, error) {
		return ServerlessProjects{Held: []string{"u"}}, nil
	}, clusterMap{}, publicServices{})
	if err != nil {
		t.Fatal(err)
	}
	list, err := source.Serverless(context.Background())
	if err != nil || len(list.DBs) != 0 || !list.Skipped["u"] {
		t.Fatalf("list %+v, %v", list, err)
	}
}
