package orgguard_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// replicaRig is one pod's guard over a platform database the test can change
// behind its back, as another pod would, or take down.
type replicaRig struct {
	guard     *orgguard.Guard
	instances *flakyInstances
	suspended map[string]bool
	listsDown atomic.Bool
	now       time.Time
}

type flakyInstances struct {
	*fakestore.Instances
	down bool
}

func (f *flakyInstances) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if f.down {
		return nil, errors.New("db down")
	}
	return f.Instances.FindByProjectID(id)
}

func newReplicaRig(replicas int) *replicaRig {
	rig := &replicaRig{instances: &flakyInstances{Instances: fakestore.NewInstances()}, suspended: map[string]bool{}, now: time.Unix(1000, 0)}
	rig.instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", Status: string(domain.StatusActive)}
	rig.guard = orgguard.New(rig.instances, func(context.Context) (map[string]bool, error) {
		if rig.listsDown.Load() {
			return nil, errors.New("db down")
		}
		out := map[string]bool{}
		for id := range rig.suspended {
			out[id] = true
		}
		return out, nil
	}).WithClock(func() time.Time { return rig.now }).WithReplicas(replicas)
	return rig
}

func (r *replicaRig) check() error { return r.guard.CheckServing(context.Background(), "p1") }

// EXC-916: a suspension made on another pod never reaches this pod's Invalidate,
// so from two replicas up a read answers for a second only.
func TestReplicasSeeAnotherPodsSuspensionWithinASecond(t *testing.T) {
	rig := newReplicaRig(2)
	if err := rig.check(); err != nil {
		t.Fatal(err)
	}
	rig.suspended["o1"] = true
	rig.now = rig.now.Add(time.Second)
	if err := rig.check(); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("a second after another pod's suspension: %v, want refused", err)
	}
	delete(rig.suspended, "o1")
	rig.now = rig.now.Add(time.Second)
	if err := rig.check(); err != nil {
		t.Fatalf("a second after another pod's unsuspend: %v, want served", err)
	}
}

func TestOneReplicaKeepsItsShortCache(t *testing.T) {
	rig := newReplicaRig(1)
	_ = rig.check()
	rig.suspended["o1"] = true
	if err := rig.check(); err != nil {
		t.Fatalf("inside the 5 s cache: %v, want served as before", err)
	}
	rig.now = rig.now.Add(5 * time.Second)
	if err := rig.check(); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("past the cache: %v, want refused", err)
	}
}

// An unreadable platform database is answered the same by one replica and two:
// the project's last owner read for 5 s, then a refusal.
func TestAnUnreadableDatabaseIsTheSameForAnyReplicaCount(t *testing.T) {
	for _, replicas := range []int{1, 2} {
		rig := newReplicaRig(replicas)
		_ = rig.check()
		rig.instances.down = true
		rig.listsDown.Store(true)
		rig.now = rig.now.Add(4999 * time.Millisecond)
		if err := rig.check(); err != nil {
			t.Fatalf("%d replicas, 5 s into an outage: %v, want the last answer", replicas, err)
		}
		rig.now = rig.now.Add(time.Millisecond)
		if err := rig.check(); !errors.Is(err, orgguard.ErrCheckUnavailable) {
			t.Fatalf("%d replicas, past 5 s: %v, want ErrCheckUnavailable", replicas, err)
		}
	}
}

func TestAnOutageNeverRevivesASuspendedProject(t *testing.T) {
	rig := newReplicaRig(2)
	rig.suspended["o1"] = true
	_ = rig.check()
	rig.instances.down = true
	rig.listsDown.Store(true)
	if err := rig.check(); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("outage after a suspension was read: %v, want still refused", err)
	}
}

type hangingInstances struct{ *flakyInstances }

func (h hangingInstances) FindByProjectIDContext(ctx context.Context, id string) (*domain.DatabaseInstance, error) {
	if h.down {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.FindByProjectID(id)
}

// A database that hangs is one that cannot be read: the last answer stands.
func TestAHangingDatabaseIsAnUnreadableOne(t *testing.T) {
	store := hangingInstances{newReplicaRig(1).instances}
	guard := orgguard.New(store, func(context.Context) (map[string]bool, error) { return nil, nil }).
		WithLookupTimeout(10 * time.Millisecond).WithReplicas(2)
	if err := guard.CheckServing(context.Background(), "p1"); err != nil {
		t.Fatal(err)
	}
	store.down = true
	done := make(chan error, 1)
	go func() { done <- guard.CheckServing(context.Background(), "p1") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("hanging database: %v, want the last answer", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check hung with the database")
	}
}

// The suspension list alone can fail while projects read fine; its last copy
// used to answer for as long as that lasted.
func TestTheSuspensionListCopyHasAnAgeLimit(t *testing.T) {
	for _, replicas := range []int{1, 2} {
		rig := newReplicaRig(replicas)
		_ = rig.check()
		rig.listsDown.Store(true)
		rig.now = rig.now.Add(time.Minute - time.Millisecond)
		if err := rig.check(); err != nil {
			t.Fatalf("%d replicas, copy under a minute old: %v, want it used", replicas, err)
		}
		rig.now = rig.now.Add(time.Millisecond)
		if err := rig.check(); !errors.Is(err, orgguard.ErrCheckUnavailable) {
			t.Fatalf("%d replicas, copy a minute old: %v, want ErrCheckUnavailable", replicas, err)
		}
	}
}

// A project another pod tore down is gone here within a second, from the read
// the suspension check already makes.
func TestCheckRunningSaysWhetherTheProjectIsStillThere(t *testing.T) {
	ctx := context.Background()
	rig := newReplicaRig(2)
	running, err := rig.guard.CheckRunning(ctx, "p1")
	if err != nil || !running {
		t.Fatalf("active project: %v %v", running, err)
	}
	rig.instances.Items["p1"].Status = string(domain.StatusDeleting)
	rig.now = rig.now.Add(time.Second)
	for name, callCtx := range map[string]context.Context{"caller": ctx, "admin": orgguard.WithPlatformOverride(ctx)} {
		if running, err = rig.guard.CheckRunning(callCtx, "p1"); err != nil || running {
			t.Fatalf("%s on a project being deleted: %v %v", name, running, err)
		}
	}
	delete(rig.instances.Items, "p1")
	rig.now = rig.now.Add(time.Second)
	if running, err = rig.guard.CheckRunning(ctx, "p1"); err != nil || running {
		t.Fatalf("deleted project: %v %v", running, err)
	}
	var none *orgguard.Guard
	if running, err = none.CheckRunning(ctx, "p1"); err != nil || !running {
		t.Fatalf("nil guard: %v %v", running, err)
	}
}

func TestCheckRunningRefusesASuspendedOwner(t *testing.T) {
	rig := newReplicaRig(2)
	rig.suspended["o1"] = true
	if _, err := rig.guard.CheckRunning(context.Background(), "p1"); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("caller: %v", err)
	}
	if running, err := rig.guard.CheckRunning(orgguard.WithPlatformOverride(context.Background()), "p1"); err != nil || !running {
		t.Fatalf("admin: %v %v", running, err)
	}
}
