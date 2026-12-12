package warmpool

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func sourceCluster(project string, serverless bool, annotations map[string]string) *unstructured.Unstructured {
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{
		ProjectID: project, Infra: domain.NewInfraNames(project), Namespace: "ns-" + project, Serverless: serverless,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", CPU: "500m", Memory: "512Mi"},
	})
	cluster.SetAnnotations(annotations)
	return cluster
}

func asleepAnnotations(project string) map[string]string {
	return map[string]string{
		k8s.FencedInstancesAnnotation: `["*"]`, ProjectAnnotation: project, AsleepSinceAnnotation: "2026-12-12T00:05:00Z",
	}
}

func newTestSource(t *testing.T, kube *k8s.MockClient, inspector DiskInspector, namespaces ...string) *KubeSource {
	t.Helper()
	source, err := NewKubeSource(kube, func(context.Context) ([]string, error) { return namespaces, nil }, inspector)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func TestSourceListsTheDatabasesThePoolPutToSleep(t *testing.T) {
	kube := k8s.NewMockClient()
	kube.CRDs["ns-a/a-postgres"] = sourceCluster("a", true, asleepAnnotations("a"))
	cold := asleepAnnotations("b")
	cold["cnpg.io/hibernation"] = "on"
	kube.CRDs["ns-b/b-postgres"] = sourceCluster("b", true, cold)
	candidates, err := newTestSource(t, kube, &fakeInspector{node: testNode}, "ns-a", "ns-b").Sleepers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 2 {
		t.Fatalf("candidates %+v", candidates)
	}
	warm, coldOne := candidates[0], candidates[1]
	if warm.DB.ProjectID != "a" || warm.DB.Pod != "a-postgres-1" || warm.DB.Sold != (Size{CPUMilli: 500, MemBytes: 512 * mib}) {
		t.Fatalf("db %+v", warm.DB)
	}
	if !warm.Sleeper.Warm || warm.Sleeper.Node != testNode || warm.Sleeper.IdleSince.IsZero() || warm.Sleeper.Disk != warm.DB.Disk() {
		t.Fatalf("sleeper %+v", warm.Sleeper)
	}
	if coldOne.Sleeper.Warm {
		t.Fatalf("a hibernated database reads warm: %+v", coldOne.Sleeper)
	}
}

// Only the pool's own sleepers: an awake serverless database, a fenced cluster
// that is not serverless, and one fenced by hand (no project) are left alone.
func TestSourceLeavesOutWhatThePoolDidNotPutToSleep(t *testing.T) {
	kube := k8s.NewMockClient()
	kube.CRDs["ns-a/a-postgres"] = sourceCluster("a", true, nil)
	kube.CRDs["ns-b/b-postgres"] = sourceCluster("b", false, asleepAnnotations("b"))
	kube.CRDs["ns-c/c-postgres"] = sourceCluster("c", true, map[string]string{k8s.FencedInstancesAnnotation: `["*"]`})
	candidates, err := newTestSource(t, kube, &fakeInspector{node: testNode}, "ns-a", "ns-b", "ns-c").Sleepers(context.Background())
	if err != nil || len(candidates) != 0 {
		t.Fatalf("candidates %+v %v", candidates, err)
	}
}

// A database whose server cannot be read is left out, never placed by a guess.
func TestSourceLeavesOutADatabaseWithoutAKnownServer(t *testing.T) {
	kube := k8s.NewMockClient()
	kube.CRDs["ns-a/a-postgres"] = sourceCluster("a", true, asleepAnnotations("a"))
	candidates, err := newTestSource(t, kube, &fakeInspector{err: ErrNotLocal}, "ns-a").Sleepers(context.Background())
	if err != nil || len(candidates) != 0 {
		t.Fatalf("candidates %+v %v", candidates, err)
	}
}

func TestSourceLeavesOutAMultiCopyDatabase(t *testing.T) {
	kube := k8s.NewMockClient()
	cluster := sourceCluster("a", true, asleepAnnotations("a"))
	_ = unstructured.SetNestedField(cluster.Object, int64(3), "spec", "instances")
	kube.CRDs["ns-a/a-postgres"] = cluster
	candidates, err := newTestSource(t, kube, &fakeInspector{node: testNode}, "ns-a").Sleepers(context.Background())
	if err != nil || len(candidates) != 0 {
		t.Fatalf("candidates %+v %v", candidates, err)
	}
}

func TestSourceReportsNamespacesItCannotList(t *testing.T) {
	source, err := NewKubeSource(k8s.NewMockClient(), func(context.Context) ([]string, error) { return nil, errors.New("store down") }, &fakeInspector{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Sleepers(context.Background()); err == nil {
		t.Fatal("an unreadable project list read as no sleepers")
	}
	if _, err := NewKubeSource(nil, nil, nil); err == nil {
		t.Fatal("no parts accepted")
	}
}
