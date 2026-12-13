package warmpool

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	testNamespace = "proj-abc"
	testClaim     = "proj-abc-postgres-1"
	testPod       = "proj-abc-postgres-1"
	testNode      = "node-a"
)

type fakeInspector struct {
	node     string
	pods     []string
	err      error
	consults int
}

func (f *fakeInspector) DiskNode(context.Context, DiskID) (string, error) {
	f.consults++
	return f.node, f.err
}

func (f *fakeInspector) DiskPods(context.Context, DiskID) ([]string, error) {
	f.consults++
	return f.pods, f.err
}

type fakeGuard struct{ err error }

func (g fakeGuard) Guard(context.Context, Lease) (time.Duration, error) { return time.Minute, g.err }

func testLease() Lease {
	return Lease{Disk: DiskID{Namespace: testNamespace, PVC: testClaim}, Holder: "waker", Token: 7}
}

func testTarget() Target {
	return Target{Node: testNode, Namespace: testNamespace, Pod: testPod}
}

func newTestLocalDisk(t *testing.T, inspector DiskInspector, guard LeaseGuard) *LocalDisk {
	t.Helper()
	attacher, err := NewLocalDisk(inspector, guard)
	if err != nil {
		t.Fatal(err)
	}
	return attacher
}

func TestLocalDiskAttachesToThePodAlreadyHoldingItOnItsNode(t *testing.T) {
	inspector := &fakeInspector{node: testNode, pods: []string{testPod}}
	if err := newTestLocalDisk(t, inspector, fakeGuard{}).Attach(context.Background(), testLease(), testTarget()); err != nil {
		t.Fatalf("attach: %v", err)
	}
}

func TestLocalDiskRefusesAnotherServer(t *testing.T) {
	inspector := &fakeInspector{node: "node-b", pods: []string{testPod}}
	err := newTestLocalDisk(t, inspector, fakeGuard{}).Attach(context.Background(), testLease(), testTarget())
	if !errors.Is(err, ErrWrongNode) {
		t.Fatalf("a local disk on node-b woke on %s: %v", testNode, err)
	}
}

// The fencing rule: a second pod on the disk refuses the attach, even when the
// target pod holds it too.
func TestLocalDiskRefusesADiskASecondPodMounts(t *testing.T) {
	inspector := &fakeInspector{node: testNode, pods: []string{testPod, "intruder"}}
	err := newTestLocalDisk(t, inspector, fakeGuard{}).Attach(context.Background(), testLease(), testTarget())
	if !errors.Is(err, ErrDiskInUse) {
		t.Fatalf("two pods on one disk were allowed: %v", err)
	}
}

func TestLocalDiskRefusesADiskOnlyAnotherPodMounts(t *testing.T) {
	inspector := &fakeInspector{node: testNode, pods: []string{"intruder"}}
	err := newTestLocalDisk(t, inspector, fakeGuard{}).Attach(context.Background(), testLease(), testTarget())
	if !errors.Is(err, ErrDiskInUse) {
		t.Fatalf("got %v", err)
	}
}

func TestLocalDiskRefusesATargetThatDoesNotMountTheDisk(t *testing.T) {
	inspector := &fakeInspector{node: testNode}
	err := newTestLocalDisk(t, inspector, fakeGuard{}).Attach(context.Background(), testLease(), testTarget())
	if !errors.Is(err, ErrNotMounted) {
		t.Fatalf("got %v", err)
	}
}

func TestLocalDiskAttachStopsOnALostLeaseBeforeLooking(t *testing.T) {
	inspector := &fakeInspector{node: testNode, pods: []string{testPod}}
	attacher := newTestLocalDisk(t, inspector, fakeGuard{err: storage.ErrWarmDiskLeaseLost})
	if err := attacher.Attach(context.Background(), testLease(), testTarget()); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
	if inspector.consults != 0 {
		t.Fatalf("a stale holder still read the disk %d times", inspector.consults)
	}
}

func TestLocalDiskRefusesATargetInAnotherNamespace(t *testing.T) {
	target := testTarget()
	target.Namespace = "proj-other"
	inspector := &fakeInspector{node: testNode, pods: []string{testPod}}
	if err := newTestLocalDisk(t, inspector, fakeGuard{}).Attach(context.Background(), testLease(), target); !errors.Is(err, ErrInvalidDisk) {
		t.Fatalf("got %v", err)
	}
}

func TestLocalDiskRefusesAnIncompleteTarget(t *testing.T) {
	for _, target := range []Target{
		{Namespace: testNamespace, Pod: testPod},
		{Node: testNode, Namespace: testNamespace},
	} {
		inspector := &fakeInspector{node: testNode, pods: []string{testPod}}
		if err := newTestLocalDisk(t, inspector, fakeGuard{}).Attach(context.Background(), testLease(), target); !errors.Is(err, ErrInvalidDisk) {
			t.Fatalf("%+v: got %v", target, err)
		}
	}
}

func TestLocalDiskPassesInspectorFailuresOn(t *testing.T) {
	boom := errors.New("api down")
	inspector := &fakeInspector{err: boom}
	if err := newTestLocalDisk(t, inspector, fakeGuard{}).Attach(context.Background(), testLease(), testTarget()); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

func TestLocalDiskDetachNeedsALiveLease(t *testing.T) {
	inspector := &fakeInspector{node: testNode, pods: []string{testPod}}
	if err := newTestLocalDisk(t, inspector, fakeGuard{}).Detach(context.Background(), testLease(), testTarget()); err != nil {
		t.Fatalf("detach: %v", err)
	}
	lost := newTestLocalDisk(t, inspector, fakeGuard{err: storage.ErrWarmDiskLeaseLost})
	if err := lost.Detach(context.Background(), testLease(), testTarget()); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
}

func TestNewLocalDiskNeedsItsParts(t *testing.T) {
	if _, err := NewLocalDisk(nil, fakeGuard{}); err == nil {
		t.Fatal("no inspector accepted")
	}
	if _, err := NewLocalDisk(&fakeInspector{}, nil); err == nil {
		t.Fatal("no guard accepted")
	}
}
