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
	source, err := NewKubeServerless(func(context.Context) ([]ServerlessProject, error) { return projects, nil }, clusters, services)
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
		"ns-d/d-postgres": sourceCluster("d", true, nil),
	}
	services := publicServices{
		"ns-a/a-postgres-public": {Exists: true, Port: 30001},
		"ns-b/b-postgres-public": {Exists: true, Port: 30002, WakerNode: "node-1"},
		"ns-c/c-postgres-public": {Exists: true, Port: 30003},
	}
	dbs, err := newServerlessSource(t, clusters, services, project("a"), project("b"), project("c"), project("d")).Serverless(context.Background())
	if err != nil {
		t.Fatal(err)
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
	dbs, err := newServerlessSource(t, clusters, services, project("a"), project("b")).Serverless(context.Background())
	if err != nil || len(dbs) != 0 {
		t.Fatalf("dbs %+v, %v", dbs, err)
	}
}

func TestKubeServerless_FailsWhenTheProjectsCannotBeListed(t *testing.T) {
	source, _ := NewKubeServerless(func(context.Context) ([]ServerlessProject, error) { return nil, errors.New("db down") }, clusterMap{}, publicServices{})
	if _, err := source.Serverless(context.Background()); err == nil {
		t.Fatal("no error")
	}
}
