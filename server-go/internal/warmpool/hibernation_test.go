package warmpool

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// takeLeases hands out one lease at a time, like the Fence.
type takeLeases struct {
	token      int64
	held       bool
	taken      []DiskID
	released   int
	releaseErr error
}

func (l *takeLeases) Take(_ context.Context, disk DiskID, holder string) (Lease, error) {
	if l.held {
		return Lease{}, storage.ErrWarmDiskLeased
	}
	l.held = true
	l.taken = append(l.taken, disk)
	return Lease{Disk: disk, Holder: holder, Token: l.token}, nil
}

func (l *takeLeases) Release(_ context.Context, _ Lease) error {
	l.held = false
	l.released++
	return l.releaseErr
}

// recordingWaker stands in for the Pool's wake for a resume.
type recordingWaker struct{ woken []Database }

func (r *recordingWaker) WakeOnResume(_ context.Context, db Database) error {
	r.woken = append(r.woken, db)
	return nil
}

func newTestHibernation(t *testing.T, leases *takeLeases, clusters *rvClusters) *Hibernation {
	t.Helper()
	return newTestHibernationWaking(t, leases, clusters, &recordingWaker{})
}

func newTestHibernationWaking(t *testing.T, leases *takeLeases, clusters *rvClusters, waker Waker) *Hibernation {
	t.Helper()
	writer := newTestWriter(t, &budgetGuard{budget: 5 * time.Second}, clusters, newRVPods(0))
	gate, err := NewHibernation(leases, writer, "provisioning-0", waker)
	if err != nil {
		t.Fatal(err)
	}
	return gate
}

func TestHibernationManagesOnlyAClusterThePoolWrote(t *testing.T) {
	gate := newTestHibernation(t, &takeLeases{token: 4}, newRVClusters(0))
	if gate.Manages(newRVClusters(0).obj) {
		t.Error("a cluster the pool never wrote is managed")
	}
	if !gate.Manages(newRVClusters(3).obj) {
		t.Error("a cluster carrying a pool lease token is not managed")
	}
	untouched := newRVClusters(0).obj
	untouched.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	if !gate.Manages(untouched) {
		t.Error("a serverless cluster the pool has not written yet is not managed")
	}
}

// A pause or resume of a pooled database takes the disk's lease and writes
// through the Writer, so it neither races a sleep or wake in flight nor lands
// after a later holder's work (review of PR 1001, finding 2).
func TestHibernationFlipsUnderTheDiskLeaseThroughTheWriter(t *testing.T) {
	leases := &takeLeases{token: 4}
	clusters := newRVClusters(3)
	gate := newTestHibernation(t, leases, clusters)
	if err := gate.SetHibernation(context.Background(), clusters.obj.DeepCopy(), "on"); err != nil {
		t.Fatal(err)
	}
	annotations := clusters.obj.GetAnnotations()
	if annotations["cnpg.io/hibernation"] != "on" || storedToken(t, annotations) != 4 {
		t.Fatalf("annotations %v", annotations)
	}
	if len(leases.taken) != 1 || leases.taken[0] != (DiskID{Namespace: testNamespace, PVC: testCluster + "-1"}) || leases.released != 1 {
		t.Fatalf("leases taken %v, released %d", leases.taken, leases.released)
	}
}

func TestHibernationLeasesThePrimarysDisk(t *testing.T) {
	leases := &takeLeases{token: 4}
	clusters := newRVClusters(3)
	if err := unstructured.SetNestedField(clusters.obj.Object, testCluster+"-2", "status", "currentPrimary"); err != nil {
		t.Fatal(err)
	}
	gate := newTestHibernation(t, leases, clusters)
	if err := gate.SetHibernation(context.Background(), clusters.obj.DeepCopy(), "off"); err != nil {
		t.Fatal(err)
	}
	if leases.taken[0].PVC != testCluster+"-2" {
		t.Fatalf("leased %v", leases.taken)
	}
}

func TestHibernationRefusesWhileThePoolHoldsTheDisk(t *testing.T) {
	leases := &takeLeases{token: 4, held: true}
	clusters := newRVClusters(3)
	gate := newTestHibernation(t, leases, clusters)
	err := gate.SetHibernation(context.Background(), clusters.obj.DeepCopy(), "on")
	if !errors.Is(err, storage.ErrWarmDiskLeased) || clusters.updates != 0 {
		t.Fatalf("got %v after %d updates", err, clusters.updates)
	}
}

func TestHibernationReleasesTheLeaseWhenTheWriteIsRefused(t *testing.T) {
	leases := &takeLeases{token: 4}
	clusters := newRVClusters(5)
	gate := newTestHibernation(t, leases, clusters)
	err := gate.SetHibernation(context.Background(), clusters.obj.DeepCopy(), "on")
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) || clusters.updates != 0 || leases.released != 1 {
		t.Fatalf("got %v after %d updates, %d releases", err, clusters.updates, leases.released)
	}
}

func TestNewHibernationNeedsAllParts(t *testing.T) {
	writer := newTestWriter(t, &budgetGuard{}, newRVClusters(0), newRVPods(0))
	waker := &recordingWaker{}
	if _, err := NewHibernation(nil, writer, "h", waker); err == nil {
		t.Error("no leases accepted")
	}
	if _, err := NewHibernation(&takeLeases{}, nil, "h", waker); err == nil {
		t.Error("no writer accepted")
	}
	if _, err := NewHibernation(&takeLeases{}, writer, "", waker); err == nil {
		t.Error("no holder accepted")
	}
	if _, err := NewHibernation(&takeLeases{}, writer, "h", nil); err == nil {
		t.Error("no waker accepted")
	}
}

// asleepCluster is a one-instance serverless Cluster the pool put to sleep.
func asleepCluster() *unstructured.Unstructured {
	cluster := sourceCluster("abc", true, asleepAnnotations("abc"))
	cluster.SetNamespace(testNamespace)
	cluster.SetName(testCluster)
	return cluster
}

// A resume of a database asleep in the pool is the pool's wake, for the
// database the Cluster describes (review of PR 1004, finding 1).
func TestHibernationWakeHandsThePoolTheDatabase(t *testing.T) {
	waker := &recordingWaker{}
	gate := newTestHibernationWaking(t, &takeLeases{token: 4}, newRVClusters(0), waker)
	if err := gate.Wake(context.Background(), asleepCluster()); err != nil {
		t.Fatal(err)
	}
	want := Database{ProjectID: "abc", Namespace: testNamespace, Cluster: testCluster, Pod: testCluster + "-1", Sold: Size{CPUMilli: 500, MemBytes: 512 * mib}}
	if len(waker.woken) != 1 || waker.woken[0] != want {
		t.Fatalf("woken %+v", waker.woken)
	}
}

func TestHibernationWakeRefusesACLusterItCannotReadFully(t *testing.T) {
	waker := &recordingWaker{}
	gate := newTestHibernationWaking(t, &takeLeases{token: 4}, newRVClusters(0), waker)
	noProject := asleepCluster()
	noProject.SetAnnotations(map[string]string{k8s.FencedInstancesAnnotation: `["*"]`})
	if err := gate.Wake(context.Background(), noProject); err == nil || len(waker.woken) != 0 {
		t.Fatalf("got %v, woken %+v", err, waker.woken)
	}
}

// A flip that landed is reported as landed even when the release fails after
// it: the lease lapses on its own, and a reported failure would make Pause undo
// the backup suspension of a database that is hibernated (review of PR 1001, round 3).
func TestHibernationReportsALandedFlipWhenOnlyTheReleaseFails(t *testing.T) {
	leases := &takeLeases{token: 4, releaseErr: storage.ErrWarmDiskLeaseLost}
	clusters := newRVClusters(3)
	gate := newTestHibernation(t, leases, clusters)
	if err := gate.SetHibernation(context.Background(), clusters.obj.DeepCopy(), "on"); err != nil {
		t.Fatalf("a landed flip was reported as failed: %v", err)
	}
	if clusters.obj.GetAnnotations()["cnpg.io/hibernation"] != "on" || leases.released != 1 {
		t.Fatalf("annotations %v, %d releases", clusters.obj.GetAnnotations(), leases.released)
	}
}

func TestHibernationReportsBothErrorsWhenTheWriteAndTheReleaseFail(t *testing.T) {
	releaseErr := errors.New("platform database down")
	leases := &takeLeases{token: 4, releaseErr: releaseErr}
	clusters := newRVClusters(5)
	gate := newTestHibernation(t, leases, clusters)
	err := gate.SetHibernation(context.Background(), clusters.obj.DeepCopy(), "on")
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) || !errors.Is(err, releaseErr) {
		t.Fatalf("got %v", err)
	}
}
