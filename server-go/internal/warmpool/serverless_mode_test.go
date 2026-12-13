package warmpool

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// modeClusters is a stored one-instance Cluster made as serverless (ReadWriteOncePod disk), with
// the label on or off, asleep or not. Only a database that has slept carries the project annotation.
func modeClusters(serverless, asleep bool) *rvClusters {
	var annotations map[string]string
	if asleep {
		annotations = asleepAnnotations("abc")
	}
	cluster := sourceCluster("abc", true, annotations)
	if !serverless {
		cluster.SetLabels(nil)
	}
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
	if err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), "abc", true); err != nil {
		t.Fatal(err)
	}
	if !labelled(clusters.obj) || storedToken(t, clusters.obj.GetAnnotations()) != 4 || leases.released != 1 || len(leases.taken) != 1 {
		t.Fatalf("labels %v, annotations %v, leases %+v", clusters.obj.GetLabels(), clusters.obj.GetAnnotations(), leases)
	}
}

func TestSetServerlessOffRemovesTheLabelFromAnAwakeCluster(t *testing.T) {
	clusters := modeClusters(true, false)
	gate := newTestHibernation(t, &takeLeases{token: 4}, clusters)
	if err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), "abc", false); err != nil {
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
	err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), "abc", false)
	if !errors.Is(err, ErrAsleep) || !labelled(clusters.obj) {
		t.Fatalf("got %v, labels %v", err, clusters.obj.GetLabels())
	}
}

func TestSetServerlessWaitsForTheLeaseTheSleepHolds(t *testing.T) {
	clusters := modeClusters(false, false)
	gate := newTestHibernation(t, &takeLeases{token: 4, held: true}, clusters)
	err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), "abc", true)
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
	if err := gate.CanSleep(clusters.obj, "abc"); err == nil {
		t.Fatal("a three-copy cluster can sleep")
	}
	err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), "abc", true)
	if !errors.Is(err, ErrCannotSleep) || labelled(clusters.obj) {
		t.Fatalf("got %v, labels %v", err, clusters.obj.GetLabels())
	}
	one := modeClusters(false, false)
	if err := gate.CanSleep(one.obj, "abc"); err != nil {
		t.Fatalf("a one-copy cluster cannot sleep: %v", err)
	}
}

// A database that never slept has no project annotation; it can still be switched.
func TestSetServerlessWorksOnAClusterThatNeverSlept(t *testing.T) {
	clusters := modeClusters(false, false)
	if _, annotated := clusters.obj.GetAnnotations()[ProjectAnnotation]; annotated {
		t.Fatal("the fixture carries the annotation only a sleep writes")
	}
	gate := newTestHibernation(t, &takeLeases{token: 4}, clusters)
	if err := gate.CanSleep(clusters.obj, "abc"); err != nil {
		t.Fatalf("CanSleep: %v", err)
	}
	if err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), "abc", true); err != nil || !labelled(clusters.obj) {
		t.Fatalf("got %v, labels %v", err, clusters.obj.GetLabels())
	}
	if err := gate.CanSleep(clusters.obj, ""); err == nil {
		t.Fatal("a cluster with no project named can sleep")
	}
}

// Only a database created serverless has a ReadWriteOncePod disk; the others are refused,
// and the one-second probes go in when the switch is allowed.
func TestSetServerlessRefusesADiskTwoPodsCouldMount(t *testing.T) {
	plain := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{
		ProjectID: "abc", Infra: domain.NewInfraNames("abc"), Namespace: testNamespace,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", CPU: "500m", Memory: "512Mi"},
	})
	plain.SetName(testCluster)
	clusters := &rvClusters{obj: plain, rv: 1}
	clusters.obj.SetResourceVersion("1")
	gate := newTestHibernation(t, &takeLeases{token: 4}, clusters)
	err := gate.SetServerless(context.Background(), clusters.obj.DeepCopy(), "abc", true)
	if !errors.Is(err, ErrNeedsOnePodDisk) || labelled(clusters.obj) {
		t.Fatalf("got %v, labels %v", err, clusters.obj.GetLabels())
	}

	allowed := modeClusters(false, false)
	_ = unstructured.SetNestedField(allowed.obj.Object, map[string]interface{}{}, "spec", "probes")
	gate = newTestHibernation(t, &takeLeases{token: 4}, allowed)
	if err := gate.SetServerless(context.Background(), allowed.obj.DeepCopy(), "abc", true); err != nil {
		t.Fatal(err)
	}
	readiness, _, _ := unstructured.NestedInt64(allowed.obj.Object, "spec", "probes", "readiness", "periodSeconds")
	if readiness != 1 {
		t.Fatalf("probes %v", allowed.obj.Object["spec"])
	}
}

// A database switched to always-on is not fenced by a sleep that read it while it was serverless.
func TestKubeStepsRefuseToFenceADatabaseThatIsNoLongerServerless(t *testing.T) {
	w := newStepsWorld(t, 0, 0)
	cluster := w.kube.CRDs[testNamespace+"/"+testCluster]
	cluster.SetLabels(nil)
	err := w.steps.SetFence(context.Background(), testLease(), testDatabase(), true, time.Now())
	if !errors.Is(err, ErrNotServerless) {
		t.Fatalf("got %v", err)
	}
	if _, fenced := w.annotations()[k8s.FencedInstancesAnnotation]; fenced {
		t.Fatalf("the always-on database was fenced: %v", w.annotations())
	}
	cluster.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	if err := w.steps.SetFence(context.Background(), testLease(), testDatabase(), true, time.Now()); err != nil {
		t.Fatalf("control: a serverless database is fenced: %v", err)
	}
}

// The sleep pass gives the port back when the fence is refused for that reason.
func TestSleepLoopGivesThePortBackWhenTheDatabaseTurnedAlwaysOn(t *testing.T) {
	f := newSleepFixture(t, awakeDB("a"))
	f.pool.err = ErrNotServerless
	start := f.clock
	f.activity.samples["ns-a"] = []ActivitySample{still(start), still(start.Add(31 * time.Minute)), still(start.Add(31 * time.Minute))}
	f.pass(0)
	report := f.pass(31 * time.Minute)
	if _, routed := f.routes.routes["a"]; routed || len(f.public.toWaker) != 0 || len(report.Slept) != 0 {
		t.Fatalf("route kept %+v %+v, report %+v", f.routes.routes, f.public, report)
	}
}
