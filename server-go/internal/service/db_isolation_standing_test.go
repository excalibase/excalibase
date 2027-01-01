package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// standingKube runs during once, at the moment the next public Service is about to be written.
type standingKube struct {
	*k8s.MockClient
	during func()
}

func (k *standingKube) EnsurePublicDBService(ctx context.Context, namespace string, spec k8s.PublicDBServiceSpec) error {
	if during := k.during; during != nil {
		k.during = nil
		during()
	}
	return k.MockClient.EnsurePublicDBService(ctx, namespace, spec)
}

// standingHarness is a project on dbType with an open port whose owner may be stopped: the standing first, then the
// step that closes the port, as the admin console does it. The step takes no lease, so it can run during a move.
type standingHarness struct {
	isolation *DBIsolationService
	republish PublicEndpointReconciler
	kube      *standingKube
	pools     *fakePoolStore
	inst      *domain.DatabaseInstance
	step      *SuspendedEndpoints
	stopped   bool   // the owner of the project's organisation is suspended
	makerGone bool   // the account that made the project, and does not own the organisation, is suspended
	asked     func() // runs once, after the next answer about the standing
	unread    int    // the question with this number, counted down from here, is not answered
}

func newStandingHarness(t *testing.T, dbType domain.DatabaseType) *standingHarness {
	t.Helper()
	h := &standingHarness{}
	var endpoints *DBEndpointService
	dns := &fakeHostRecords{records: map[string]string{}}
	if dbType == domain.MySQL {
		f := newMySQLEndpointFixture(t)
		if _, err := f.svc.SetPublic(context.Background(), f.inst.ProjectID, true); err != nil {
			t.Fatal(err)
		}
		f.kube.PoolAddresses = map[string]string{"": defaultEdgeAddress, defaultEdgePool: defaultEdgeAddress, isolationPool: isolationAddress}
		f.inst.OrgID = "org-1"
		h.pools, h.inst, endpoints, h.republish = newFakePoolStore(f.inst.ProjectID), f.inst, f.svc, f.svc
		h.kube = &standingKube{MockClient: f.kube}
		f.svc.UseAddressPools(h.pools, isolationPool, defaultEdgePool)
	} else {
		f := newIsolationHarness(t)
		f.instance.OrgID = "org-1"
		h.pools, h.inst, endpoints, h.republish = f.pools, f.instance, f.svc, f.reader
		h.kube = &standingKube{MockClient: f.kube}
	}
	instances := fakestore.NewInstances()
	instances.Items[h.inst.ProjectID] = h.inst
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		if h.unread--; h.unread == 0 {
			return nil, errors.New("platform db down")
		}
		answer := map[string]bool{"org-1": h.stopped}
		if asked := h.asked; asked != nil {
			h.asked = nil
			asked()
		}
		return answer, nil
	}).WithSuspendedUsers(func(context.Context) (map[string]bool, error) {
		return map[string]bool{"maker": h.makerGone}, nil
	})
	h.inst.OwnerID = "maker"
	endpoints.kube = h.kube
	endpoints.SetOrgGuard(guard)
	h.isolation = NewDBIsolationService(DBIsolationConfig{
		Endpoints: endpoints, Republish: h.republish, Pools: h.pools, DNS: dns, Pool: isolationPool, Address: isolationAddress,
	})
	h.step = NewSuspendedEndpoints(instances, h.republish, guard, endpoints.claimer)
	return h
}

func (h *standingHarness) stop(t *testing.T) {
	t.Helper()
	h.stopped = true
	if err := h.step.Stop(context.Background(), h.inst.ProjectID); err != nil {
		t.Fatal(err)
	}
}

// closed fails when anything of the project still answers from outside.
func (h *standingHarness) closed(t *testing.T, when string) {
	t.Helper()
	for name := range h.kube.PublicDBServices {
		t.Errorf("%s: the public Service %s is there", when, name)
	}
	if len(h.kube.PublicDBIngress) != 0 {
		t.Errorf("%s: the ingress is open: %v", when, h.kube.PublicDBIngress)
	}
}

// release opens the port again and says on which pool.
func (h *standingHarness) release(t *testing.T) string {
	t.Helper()
	h.stopped = false
	if err := h.step.Restore(context.Background(), h.inst.ProjectID); err != nil {
		t.Fatal(err)
	}
	spec, ok := h.kube.PublicDBServices[h.inst.Namespace+"/"+publicServiceName(h.inst)]
	if !ok {
		t.Fatal("the port is not open after the release")
	}
	return spec.AddressPool
}

type isolationMove struct {
	run  func(*DBIsolationService, context.Context, string) (DBIsolationResult, error)
	from domain.DBAddressPool
	pool string
}

// EXC-1491: a move never opens a port that was closed for the owner's standing, whether the closing came before the
// move or in the middle of it, and the release opens it at the address it was moved to.
func TestMoveKeepsAClosedPortClosed(t *testing.T) {
	moves := map[string]isolationMove{
		"to the quarantine address": {(*DBIsolationService).Isolate, domain.DBAddressPoolDefault, isolationPool},
		"back to the shared one":    {(*DBIsolationService).Restore, domain.DBAddressPoolQuarantine, defaultEdgePool},
	}
	for _, dbType := range []domain.DatabaseType{domain.PostgreSQL, domain.MySQL} {
		for name, m := range moves {
			t.Run(string(dbType)+" "+name+" closed before the move", func(t *testing.T) {
				h := newMoveHarness(t, dbType, m.from)
				h.stop(t)
				h.moveKeepsClosed(t, m)
			})
			t.Run(string(dbType)+" "+name+" closed during the move", func(t *testing.T) {
				h := newMoveHarness(t, dbType, m.from)
				h.kube.during = func() { h.stop(t) }
				h.moveKeepsClosed(t, m)
			})
		}
	}
}

// newMoveHarness has the open port at the address the move starts from.
func newMoveHarness(t *testing.T, dbType domain.DatabaseType, from domain.DBAddressPool) *standingHarness {
	t.Helper()
	h := newStandingHarness(t, dbType)
	if from == domain.DBAddressPoolQuarantine {
		if _, err := h.isolation.Isolate(context.Background(), h.inst.ProjectID); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h *standingHarness) moveKeepsClosed(t *testing.T, m isolationMove) {
	t.Helper()
	_, err := m.run(h.isolation, context.Background(), h.inst.ProjectID)
	h.closed(t, "after the move")
	if err != nil {
		t.Errorf("the move: %v", err)
	}
	if pool := h.release(t); pool != m.pool {
		t.Errorf("after the release the port is on %q, want %q", pool, m.pool)
	}
}

// A release in the middle of a move finds the project busy and is made again by the pass that finishes releases; the
// port is then open at the new address.
func TestReleaseDuringAMoveEndsOpenAtTheNewAddress(t *testing.T) {
	for _, dbType := range []domain.DatabaseType{domain.PostgreSQL, domain.MySQL} {
		t.Run(string(dbType), func(t *testing.T) {
			h := newStandingHarness(t, dbType)
			h.stop(t)
			h.asked = func() {
				h.stopped = false
				if err := h.step.Restore(context.Background(), h.inst.ProjectID); !errors.Is(err, ErrProjectOperationRunning) {
					t.Errorf("the release during the move: %v, want that it is tried again", err)
				}
			}
			if _, err := h.isolation.Isolate(context.Background(), h.inst.ProjectID); err != nil {
				t.Errorf("the move: %v", err)
			}
			if pool := h.release(t); pool != isolationPool {
				t.Errorf("the port is on %q, want %q", pool, isolationPool)
			}
		})
	}
}

// A standing that cannot be read fails the move and takes no port away: it is put back where it was.
func TestAMoveWhoseStandingCannotBeReadIsPutBackOpen(t *testing.T) {
	for question := 1; question <= 3; question++ {
		h := newStandingHarness(t, domain.PostgreSQL)
		h.unread = question
		if _, err := h.isolation.Isolate(context.Background(), h.inst.ProjectID); !errors.Is(err, orgguard.ErrCheckUnavailable) {
			t.Errorf("question %d: %v", question, err)
		}
		for _, name := range projectServiceNames() {
			if spec, ok := h.kube.PublicDBServices[h.inst.Namespace+"/"+name]; !ok || spec.AddressPool != defaultEdgePool {
				t.Errorf("question %d: %s open %v on %q, want the address it had", question, name, ok, spec.AddressPool)
			}
		}
	}
}

// The sweep of lapsed blocks renders the Services again: for a closed port it writes nothing and only drops the rows.
func TestTheSweepOfLapsedBlocksLeavesAClosedPortClosed(t *testing.T) {
	h := newStandingHarness(t, domain.PostgreSQL)
	svc := h.isolation.endpoints
	bans := guardOn(svc, true, "cilium")
	lapsed := testBan(t, h.inst.ProjectID, "203.0.113.7", 1)
	lapsed.ExpiresAt = banTestNow.Add(-time.Minute)
	bans.bans[h.inst.ProjectID] = []domain.DBEndpointBan{lapsed}
	h.stop(t)
	h.kube.during = func() { t.Error("the sweep wrote a public Service") }
	if err := svc.SweepExpiredBans(context.Background()); err != nil {
		t.Errorf("the sweep: %v", err)
	}
	h.closed(t, "after the sweep")
	if left := bans.bans[h.inst.ProjectID]; len(left) != 0 {
		t.Errorf("rows left %+v, so the sweep meets them every minute", left)
	}
	h.kube.during = nil
	h.release(t)
}
