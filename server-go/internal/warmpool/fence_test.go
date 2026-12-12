package warmpool

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// memLeases follows the store's contract closely enough to test the Fence's own logic.
type memLeases struct {
	left    time.Duration
	holder  string
	token   int64
	live    bool
	lastTTL time.Duration
	// onCheck runs inside CheckWarmDiskLease: the query's round trip.
	onCheck func()
}

func (m *memLeases) AcquireWarmDiskLease(_ context.Context, _, holder string, ttl time.Duration) (int64, error) {
	if m.live {
		return 0, storage.ErrWarmDiskLeased
	}
	m.holder, m.live, m.lastTTL = holder, true, ttl
	m.token++
	return m.token, nil
}

func (m *memLeases) RenewWarmDiskLease(_ context.Context, _, holder string, token int64, ttl time.Duration) error {
	if !m.live || holder != m.holder || token != m.token {
		return storage.ErrWarmDiskLeaseLost
	}
	m.lastTTL = ttl
	return nil
}

func (m *memLeases) ReleaseWarmDiskLease(_ context.Context, _, holder string, token int64) error {
	if !m.live || holder != m.holder || token != m.token {
		return storage.ErrWarmDiskLeaseLost
	}
	m.live = false
	return nil
}

func (m *memLeases) CheckWarmDiskLease(_ context.Context, _ string, token int64) (time.Duration, error) {
	if m.onCheck != nil {
		m.onCheck()
	}
	if !m.live || token != m.token {
		return 0, storage.ErrWarmDiskLeaseLost
	}
	if m.left == 0 {
		return 30 * time.Second, nil
	}
	return m.left, nil
}

func newTestFence(t *testing.T, store storage.WarmDiskLeaseStore) *Fence {
	t.Helper()
	fence, err := NewFence(store, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return fence
}

var testDisk = DiskID{Namespace: testNamespace, PVC: testClaim}

func TestFenceGivesOneHolderAtATime(t *testing.T) {
	store := &memLeases{}
	fence := newTestFence(t, store)
	ctx := context.Background()
	first, err := fence.Take(ctx, testDisk, "waker-1")
	if err != nil || first.Token != 1 || first.Holder != "waker-1" || first.Disk != testDisk {
		t.Fatalf("first: %+v %v", first, err)
	}
	if store.lastTTL != 30*time.Second {
		t.Fatalf("lease asked for %v", store.lastTTL)
	}
	if _, err := fence.Take(ctx, testDisk, "waker-2"); !errors.Is(err, storage.ErrWarmDiskLeased) {
		t.Fatalf("second holder: %v", err)
	}
	if _, err := fence.Guard(ctx, first); err != nil {
		t.Fatalf("guard: %v", err)
	}
	if err := fence.Renew(ctx, first); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if err := fence.Release(ctx, first); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := fence.Guard(ctx, first); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a released lease still guards: %v", err)
	}
	second, err := fence.Take(ctx, testDisk, "waker-2")
	if err != nil || second.Token <= first.Token {
		t.Fatalf("second: %+v %v", second, err)
	}
	if err := fence.Renew(ctx, first); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a stale holder renewed: %v", err)
	}
	if err := fence.Release(ctx, first); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a stale holder released the new lease: %v", err)
	}
}

func TestFenceGuardRefusesAZeroToken(t *testing.T) {
	store := &memLeases{live: true}
	if _, err := newTestFence(t, store).Guard(context.Background(), Lease{Disk: testDisk}); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("got %v", err)
	}
}

func TestFenceRefusesBadInput(t *testing.T) {
	fence := newTestFence(t, &memLeases{})
	ctx := context.Background()
	for _, disk := range []DiskID{{PVC: testClaim}, {Namespace: testNamespace}, {Namespace: "Bad_NS", PVC: testClaim}, {Namespace: testNamespace, PVC: "a/b"}} {
		if _, err := fence.Take(ctx, disk, "waker"); !errors.Is(err, ErrInvalidDisk) {
			t.Errorf("%+v: got %v", disk, err)
		}
	}
	if _, err := fence.Take(ctx, testDisk, ""); err == nil {
		t.Error("no holder accepted")
	}
}

func TestNewFenceNeedsAStoreAndASaneTTL(t *testing.T) {
	if _, err := NewFence(nil, time.Minute); err == nil {
		t.Error("no store accepted")
	}
	if _, err := NewFence(&memLeases{}, 10*time.Millisecond); err == nil {
		t.Error("a lease shorter than a second accepted")
	}
}

func TestDiskKeyJoinsNamespaceAndClaim(t *testing.T) {
	if got := testDisk.Key(); got != testNamespace+"/"+testClaim {
		t.Fatalf("got %q", got)
	}
}

// Guard hands back how long a write may take: the lease's time left less a margin.
// A lease about to lapse is treated as lost, so no write starts that could land
// after another holder took the disk.
func TestFenceGuardBoundsTheWriteByTheLeaseLeft(t *testing.T) {
	store := &memLeases{}
	fence := newTestFence(t, store)
	fence.now = (&stepClock{at: time.Unix(1_700_000_000, 0)}).Now
	ctx := context.Background()
	lease, err := fence.Take(ctx, testDisk, "waker-1")
	if err != nil {
		t.Fatal(err)
	}
	store.left = 10 * time.Second
	budget, err := fence.Guard(ctx, lease)
	if err != nil || budget != 10*time.Second-leaseMargin {
		t.Fatalf("budget %v, %v", budget, err)
	}
	store.left = leaseMargin
	if _, err := fence.Guard(ctx, lease); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a lease at its margin still guards: %v", err)
	}
}

// stepClock is a clock the test moves by hand.
type stepClock struct{ at time.Time }

func (c *stepClock) Now() time.Time { return c.at }

// The time left is measured at the database's NOW(), so the round trip of the
// check itself is already spent when the reply arrives (review of PR 1001).
func TestFenceGuardTakesTheCheckRoundTripOffTheBudget(t *testing.T) {
	store := &memLeases{}
	fence := newTestFence(t, store)
	clock := &stepClock{at: time.Unix(1_700_000_000, 0)}
	fence.now = clock.Now
	ctx := context.Background()
	lease, err := fence.Take(ctx, testDisk, "waker-1")
	if err != nil {
		t.Fatal(err)
	}
	store.left = 10 * time.Second
	store.onCheck = func() { clock.at = clock.at.Add(3 * time.Second) }
	budget, err := fence.Guard(ctx, lease)
	if err != nil || budget != 10*time.Second-leaseMargin-3*time.Second {
		t.Fatalf("budget %v, %v", budget, err)
	}
	store.onCheck = func() { clock.at = clock.at.Add(9 * time.Second) }
	if _, err := fence.Guard(ctx, lease); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a check slower than the lease left still guards: %v", err)
	}
}
