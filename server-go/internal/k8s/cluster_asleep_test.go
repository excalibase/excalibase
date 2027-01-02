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

// serverless labels a cluster the warm pool may put to sleep.
func serverless(cluster *unstructured.Unstructured) *unstructured.Unstructured {
	cluster.SetLabels(map[string]string{ServerlessLabel: "true"})
	return cluster
}

// Only the warm pool's own fence (every instance, on a serverless cluster) is a
// sleep. Any other fence, such as `kubectl cnpg fencing on` on one instance of an
// always-on database, reads exactly as before the pool existed (review of PR 1004).
func TestClusterWarmFenced_IsOnlyThePoolsFence(t *testing.T) {
	cases := map[string]struct {
		cluster *unstructured.Unstructured
		want    bool
	}{
		"serverless, every instance":   {serverless(clusterAnnotated(map[string]string{FencedInstancesAnnotation: `["*"]`})), true},
		"serverless, one instance":     {serverless(clusterAnnotated(map[string]string{FencedInstancesAnnotation: `["p-postgres-1"]`})), false},
		"serverless, no fence":         {serverless(clusterAnnotated(nil)), false},
		"always-on, every instance":    {clusterAnnotated(map[string]string{FencedInstancesAnnotation: `["*"]`}), false},
		"always-on, one instance":      {clusterAnnotated(map[string]string{FencedInstancesAnnotation: `["p-postgres-2"]`}), false},
		"serverless, unreadable fence": {serverless(clusterAnnotated(map[string]string{FencedInstancesAnnotation: `*`})), false},
	}
	for name, tc := range cases {
		if got := ClusterWarmFenced(tc.cluster); got != tc.want {
			t.Errorf("%s: warm fenced = %v", name, got)
		}
	}
}

func TestClusterAsleep_IsHibernatedOrWarmFenced(t *testing.T) {
	if ClusterAsleep(clusterAnnotated(nil)) {
		t.Error("a plain cluster reads asleep")
	}
	if !ClusterAsleep(clusterAnnotated(map[string]string{"cnpg.io/hibernation": "on"})) {
		t.Error("a hibernated cluster reads awake")
	}
	if !ClusterAsleep(serverless(clusterAnnotated(map[string]string{FencedInstancesAnnotation: `["*"]`}))) {
		t.Error("a cluster asleep in the warm pool reads awake")
	}
	for _, fence := range []string{`["*"]`, `["p-postgres-1"]`} {
		if ClusterAsleep(clusterAnnotated(map[string]string{FencedInstancesAnnotation: fence})) {
			t.Errorf("an always-on cluster fenced %s reads asleep", fence)
		}
	}
}

func TestClusterAsleepNamed_ReadsTheLiveCluster(t *testing.T) {
	mock := NewMockClient()
	mock.CRDs["ns/p-postgres"] = serverless(clusterAnnotated(map[string]string{FencedInstancesAnnotation: `["*"]`}))
	if asleep, err := ClusterAsleepNamed(context.Background(), mock, "ns", domain.NewInfraNames("p")); err != nil || !asleep {
		t.Fatalf("fenced cluster: %v %v", asleep, err)
	}
	if _, err := ClusterAsleepNamed(context.Background(), mock, "ns", domain.NewInfraNames("missing")); err == nil {
		t.Fatal("a missing cluster must be an error, not 'awake'")
	}
}

// A serverless database is asleep most of the time, so a failing archive must
// still be reported while it sleeps: the condition is the last one its instance
// wrote, and a sleep does not change it (review of PR 1004).
func TestArchivingFailures_ReportsADatabaseAsleepInTheWarmPool(t *testing.T) {
	warm := serverless(clusterWithArchiving("warm", "False", time.Now(), false))
	warm.SetAnnotations(map[string]string{FencedInstancesAnnotation: `["*"]`})
	cold := serverless(clusterWithArchiving("cold", "False", time.Now(), false))
	cold.SetAnnotations(map[string]string{FencedInstancesAnnotation: `["*"]`, "cnpg.io/hibernation": "on"})
	failures := ArchivingFailures([]*unstructured.Unstructured{warm, cold})
	if len(failures) != 2 {
		t.Fatalf("failures = %+v", failures)
	}
}

// A paused (hibernated) always-on database is still skipped, as before (EXC-758).
func TestArchivingFailures_StillSkipsAPausedDatabase(t *testing.T) {
	paused := clusterWithArchiving("paused", "False", time.Now(), false)
	paused.SetAnnotations(map[string]string{"cnpg.io/hibernation": "on"})
	if failures := ArchivingFailures([]*unstructured.Unstructured{paused}); len(failures) != 0 {
		t.Fatalf("failures = %+v", failures)
	}
}

// EXC-1561: the pause's note is written over an older one and taken out by an empty one; nothing else is touched.
func TestNoteLastRestorable_WritesAndTakesOutOnlyItsNote(t *testing.T) {
	annotations := map[string]string{"other": "kept", lastRestorableAnnotation: "older"}
	NoteLastRestorable(annotations, "2026-10-11T12:13:14Z")
	if len(annotations) != 2 || annotations["other"] != "kept" || annotations[lastRestorableAnnotation] != "2026-10-11T12:13:14Z" {
		t.Errorf("after a note: %v", annotations)
	}
	NoteLastRestorable(annotations, "")
	if len(annotations) != 1 || annotations["other"] != "kept" {
		t.Errorf("after no note: %v", annotations)
	}
}

func TestLastRestorable_IsReadOnlyOfAHibernatedCluster(t *testing.T) {
	const note = "2026-10-11T12:13:14.123456Z"
	noted := func(hibernation, moment string) *unstructured.Unstructured {
		return clusterAnnotated(map[string]string{"cnpg.io/hibernation": hibernation, lastRestorableAnnotation: moment})
	}
	cases := map[string]struct {
		cluster *unstructured.Unstructured
		want    bool
	}{
		"hibernated":                  {noted("on", note), true},
		"runs again":                  {noted("off", note), false},
		"hibernated, no note":         {clusterAnnotated(map[string]string{"cnpg.io/hibernation": "on"}), false},
		"hibernated, unreadable note": {noted("on", "yesterday"), false},
		"hibernated and serverless":   {serverless(noted("on", note)), false},
		"no annotation of any kind":   {clusterAnnotated(nil), false},
	}
	for name, tc := range cases {
		at, ok := LastRestorable(tc.cluster)
		if ok != tc.want || ok && at.Format(time.RFC3339Nano) != note {
			t.Errorf("%s: %v %v", name, at, ok)
		}
	}
}
