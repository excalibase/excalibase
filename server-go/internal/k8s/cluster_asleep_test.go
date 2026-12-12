package k8s

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func clusterAnnotated(annotations map[string]string) *unstructured.Unstructured {
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": "p-postgres", "namespace": "ns"},
	}}
	cluster.SetAnnotations(annotations)
	return cluster
}

// EXC-994: a serverless database asleep in the warm pool is fenced, not hibernated.
func TestClusterFenced_ReadsCNPGsFenceList(t *testing.T) {
	cases := map[string]struct {
		annotations map[string]string
		want        bool
	}{
		"no annotation":    {nil, false},
		"empty list":       {map[string]string{FencedInstancesAnnotation: "[]"}, false},
		"every instance":   {map[string]string{FencedInstancesAnnotation: `["*"]`}, true},
		"one instance":     {map[string]string{FencedInstancesAnnotation: `["p-postgres-1"]`}, true},
		"unreadable value": {map[string]string{FencedInstancesAnnotation: `*`}, false},
	}
	for name, tc := range cases {
		if got := ClusterFenced(clusterAnnotated(tc.annotations)); got != tc.want {
			t.Errorf("%s: fenced = %v", name, got)
		}
	}
}

func TestClusterAsleep_IsHibernatedOrFenced(t *testing.T) {
	if ClusterAsleep(clusterAnnotated(nil)) {
		t.Error("a plain cluster reads asleep")
	}
	if !ClusterAsleep(clusterAnnotated(map[string]string{"cnpg.io/hibernation": "on"})) {
		t.Error("a hibernated cluster reads awake")
	}
	if !ClusterAsleep(clusterAnnotated(map[string]string{FencedInstancesAnnotation: `["*"]`})) {
		t.Error("a fenced cluster reads awake")
	}
}

func TestClusterAsleepNamed_ReadsTheLiveCluster(t *testing.T) {
	mock := NewMockClient()
	mock.CRDs["ns/p-postgres"] = clusterAnnotated(map[string]string{FencedInstancesAnnotation: `["*"]`})
	if asleep, err := ClusterAsleepNamed(context.Background(), mock, "ns", domain.NewInfraNames("p")); err != nil || !asleep {
		t.Fatalf("fenced cluster: %v %v", asleep, err)
	}
	if _, err := ClusterAsleepNamed(context.Background(), mock, "ns", domain.NewInfraNames("missing")); err == nil {
		t.Fatal("a missing cluster must be an error, not 'awake'")
	}
}

// A fenced cluster runs no Postgres, so nothing is left unarchived: no alert.
func TestArchivingFailures_IgnoresAFencedCluster(t *testing.T) {
	cluster := clusterWithArchiving("asleep", "False", time.Now(), false)
	cluster.SetAnnotations(map[string]string{FencedInstancesAnnotation: `["*"]`})
	if failures := ArchivingFailures([]*unstructured.Unstructured{cluster}); len(failures) != 0 {
		t.Fatalf("failures = %+v", failures)
	}
}
