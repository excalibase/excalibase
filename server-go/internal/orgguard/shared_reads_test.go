package orgguard_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// gatedInstances counts project reads, and holds each one until gate is
// closed or the read's own context ends.
type gatedInstances struct {
	*fakestore.Instances
	reads atomic.Int32
	gate  chan struct{}
}

func (c *gatedInstances) FindByProjectIDContext(ctx context.Context, id string) (*domain.DatabaseInstance, error) {
	c.reads.Add(1)
	if c.gate != nil {
		select {
		case <-c.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.Instances.FindByProjectID(id)
}

type sharedRig struct {
	guard     *orgguard.Guard
	instances *gatedInstances
	orgReads  atomic.Int32
	suspended atomic.Bool
	now       time.Time
}

// newSharedRig is one of two pods; the org's standing is read by its id.
func newSharedRig(gate chan struct{}) *sharedRig {
	rig := &sharedRig{instances: &gatedInstances{Instances: fakestore.NewInstances(), gate: gate}, now: time.Unix(1000, 0)}
	rig.instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", Status: string(domain.StatusActive)}
	rig.guard = orgguard.New(rig.instances, func(context.Context) (map[string]bool, error) {
		return nil, errors.New("the whole suspension list must not be read")
	}).WithSuspendedOrg(func(_ context.Context, orgID string) (bool, error) {
		rig.orgReads.Add(1)
		return orgID == "o1" && rig.suspended.Load(), nil
	}).WithClock(func() time.Time { return rig.now }).WithReplicas(2)
	return rig
}

func (r *sharedRig) check() error { return r.guard.CheckServing(context.Background(), "p1") }

// EXC-916 review: from two replicas up a burst of checks costs one read a second,
// and another pod's suspension still lands within that second.
func TestTwoReplicasReadOncePerSecond(t *testing.T) {
	rig := newSharedRig(nil)
	for range 3 {
		if err := rig.check(); err != nil {
			t.Fatal(err)
		}
	}
	if got := rig.instances.reads.Load(); got != 1 {
		t.Fatalf("three checks in the same second read the project %d times, want 1", got)
	}
	rig.suspended.Store(true)
	rig.now = rig.now.Add(999 * time.Millisecond)
	if err := rig.check(); err != nil {
		t.Fatalf("inside the second: %v, want the answer just read", err)
	}
	rig.now = rig.now.Add(time.Millisecond)
	if err := rig.check(); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("a second after another pod's suspension: %v, want refused", err)
	}
	if got := rig.orgReads.Load(); got != 2 {
		t.Fatalf("org read %d times, want 2", got)
	}
}

// Checks that arrive while the read is under way wait for it instead of each making their own.
func TestConcurrentChecksShareOneRead(t *testing.T) {
	gate := make(chan struct{})
	rig := newSharedRig(gate)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- rig.check()
		}()
	}
	waitFor(t, func() bool { return rig.instances.reads.Load() >= 1 })
	time.Sleep(50 * time.Millisecond) // let the rest arrive behind the first read
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := rig.instances.reads.Load(); got != 1 {
		t.Fatalf("20 concurrent checks read the project %d times, want 1", got)
	}
	if got := rig.orgReads.Load(); got != 1 {
		t.Fatalf("20 concurrent checks read the org %d times, want 1", got)
	}
}

// A check whose request has ended stops waiting at once, with the request.
func TestACheckEndsWithItsRequest(t *testing.T) {
	rig := newSharedRig(make(chan struct{}))
	rig.guard.WithLookupTimeout(time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rig.guard.CheckServing(ctx, "p1") }()
	select {
	case err := <-done:
		if !errors.Is(err, orgguard.ErrCheckUnavailable) {
			t.Fatalf("ended request: %v, want ErrCheckUnavailable", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check outlived its request")
	}
}

// One replica keeps reading the org by id, cached for its five seconds.
func TestOneReplicaReadsTheOrgByIDToo(t *testing.T) {
	rig := newSharedRig(nil)
	rig.guard.WithReplicas(1)
	rig.suspended.Store(true)
	for range 3 {
		if err := rig.check(); !errors.Is(err, orgguard.ErrOrgSuspended) {
			t.Fatalf("suspended org: %v", err)
		}
	}
	if rig.orgReads.Load() != 1 || rig.instances.reads.Load() != 1 {
		t.Fatalf("one replica read org %d, project %d times, want 1 each", rig.orgReads.Load(), rig.instances.reads.Load())
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition never held")
		}
		time.Sleep(time.Millisecond)
	}
}

// EXC-916 review: a check after Invalidate never joins a read that began before it.
func TestACheckAfterInvalidateDoesNotJoinAnEarlierRead(t *testing.T) {
	gate := make(chan struct{})
	rig := newSharedRig(gate)
	done := make(chan error, 2)
	go func() { done <- rig.check() }()
	waitFor(t, func() bool { return rig.instances.reads.Load() == 1 })
	orgguard.Invalidate()
	go func() { done <- rig.check() }()
	waitFor(t, func() bool { return rig.instances.reads.Load() == 2 })
	close(gate)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
