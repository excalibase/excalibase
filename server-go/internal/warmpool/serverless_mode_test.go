package warmpool

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// modeClusters is a stored one-instance Cluster, serverless or not, asleep or not.
func modeClusters(serverless, asleep bool) *rvClusters {
	annotations := map[string]string{ProjectAnnotation: "abc"}
	if asleep {
		annotations = asleepAnnotations("abc")
	}
	cluster := sourceCluster("abc", serverless, annotations)
	cluster.SetNamespace(testNamespace)
	cluster.SetName(testCluster)
	cluster.SetResourceVersion("1")
	return &rvClusters{obj: cluster, rv: 1}
}

func labelled(obj *unstructured.Unstructured) bool {
	return obj.GetLabels()[k8s.ServerlessLabel] == "true"
}

func TestSetServerlessLabelsTheClusterUnderTheDiskLease(t *testing.T) {
	leases := &takeLeases{token: 4}
	clusters := modeClusters(false, false)
	gate := newTestHibernation(t, leases, clusters)
	if err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), true); err != nil {
		t.Fatal(err)
	}
	if !labelled(clusters.obj) || storedToken(t, clusters.obj.GetAnnotations()) != 4 || leases.released != 1 || len(leases.taken) != 1 {
		t.Fatalf("labels %v, annotations %v, leases %+v", clusters.obj.GetLabels(), clusters.obj.GetAnnotations(), leases)
	}
}

func TestSetServerlessOffRemovesTheLabelFromAnAwakeCluster(t *testing.T) {
	clusters := modeClusters(true, false)
	gate := newTestHibernation(t, &takeLeases{token: 4}, clusters)
	if err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), false); err != nil {
		t.Fatal(err)
	}
	if labelled(clusters.obj) {
		t.Fatalf("labels %v", clusters.obj.GetLabels())
	}
}

// The control: the same cluster, awake, takes the change the asleep one is refused.
func TestSetServerlessOffRefusesAClusterThatIsAsleep(t *testing.T) {
	clusters := modeClusters(true, true)
	gate := newTestHibernation(t, &takeLeases{token: 4}, clusters)
	err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), false)
	if !errors.Is(err, ErrAsleep) || !labelled(clusters.obj) {
		t.Fatalf("got %v, labels %v", err, clusters.obj.GetLabels())
	}
}

func TestSetServerlessWaitsForTheLeaseTheSleepHolds(t *testing.T) {
	clusters := modeClusters(false, false)
	gate := newTestHibernation(t, &takeLeases{token: 4, held: true}, clusters)
	err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), true)
	if !errors.Is(err, storage.ErrWarmDiskLeased) || labelled(clusters.obj) || clusters.updates != 0 {
		t.Fatalf("got %v, labels %v", err, clusters.obj.GetLabels())
	}
}

func TestSetServerlessRefusesAClusterThePoolCannotKeep(t *testing.T) {
	clusters := modeClusters(false, false)
	if err := unstructured.SetNestedField(clusters.obj.Object, int64(3), "spec", "instances"); err != nil {
		t.Fatal(err)
	}
	gate := newTestHibernation(t, &takeLeases{token: 4}, clusters)
	if err := gate.CanSleep(clusters.obj); err == nil {
		t.Fatal("a three-copy cluster can sleep")
	}
	err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), true)
	if !errors.Is(err, ErrCannotSleep) || labelled(clusters.obj) {
		t.Fatalf("got %v, labels %v", err, clusters.obj.GetLabels())
	}
	one := modeClusters(false, false)
	if err := gate.CanSleep(one.obj); err != nil {
		t.Fatalf("a one-copy cluster cannot sleep: %v", err)
	}
}
