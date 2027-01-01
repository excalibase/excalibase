package k8s

import (
	"context"
	"maps"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// A resume starts instances and the watcher; an app, a pooler or a pod with no machine yet is none of them.
func TestAResumeCountsOnlyDatabasePods(t *testing.T) {
	pod := func(name, ns, machine string, labels map[string]string) *corev1.Pod {
		p := podWithRequests(name, ns, corev1.PodRunning, 1, 1)
		p.Spec.NodeName, p.Labels = machine, labels
		return p
	}
	c := newFakeClient(
		node("n1", 4000, 8<<30, false),
		pod("pg-1", "postgres", "n1", map[string]string{"cnpg.io/cluster": "db", "cnpg.io/podRole": "instance"}),
		pod("docs-1", "documentdb", "n1", map[string]string{"cnpg.io/cluster": "db"}),
		pod("pooler", "postgres", "n1", map[string]string{"cnpg.io/cluster": "db", "cnpg.io/podRole": "pooler"}),
		pod("moco-1", "mysql", "n1", map[string]string{mocoCreatedByLabel: "moco"}),
		pod("watcher", "postgres", "n1", map[string]string{"app.kubernetes.io/name": "excalibase-watcher-go"}),
		pod("site", "postgres", "n1", map[string]string{"app.kubernetes.io/name": "shop"}),
		pod("waiting", "postgres", "", map[string]string{"cnpg.io/cluster": "db"}),
	)
	got, err := c.GetClusterCapacity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"postgres": 2, "documentdb": 1, "mysql": 1}; !maps.Equal(got.DatabasePodsIn, want) {
		t.Errorf("database pods %v, want %v", got.DatabasePodsIn, want)
	}
}
