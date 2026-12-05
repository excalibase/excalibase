package service

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

var banTestNow = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

// fakeBanStore keeps bans in memory, per project.
type fakeBanStore struct {
	mu      sync.Mutex
	bans    map[string][]domain.DBEndpointBan
	listErr error
	saveErr error
}

func newFakeBanStore() *fakeBanStore {
	return &fakeBanStore{bans: map[string][]domain.DBEndpointBan{}}
}

func (f *fakeBanStore) ListDBBans(_ context.Context, projectID string, now time.Time) ([]domain.DBEndpointBan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var active []domain.DBEndpointBan
	for _, ban := range f.bans[projectID] {
		if ban.Active(now) {
			active = append(active, ban)
		}
	}
	return active, nil
}

func (f *fakeBanStore) SaveDBBan(_ context.Context, ban domain.DBEndpointBan) (domain.DBEndpointBan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return domain.DBEndpointBan{}, f.saveErr
	}
	kept := slices.DeleteFunc(slices.Clone(f.bans[ban.ProjectID]), func(held domain.DBEndpointBan) bool { return held.CIDR == ban.CIDR })
	f.bans[ban.ProjectID] = append(kept, ban)
	return ban, nil
}

func (f *fakeBanStore) DeleteDBBan(_ context.Context, projectID, cidr string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	before := len(f.bans[projectID])
	f.bans[projectID] = slices.DeleteFunc(slices.Clone(f.bans[projectID]), func(held domain.DBEndpointBan) bool { return held.CIDR == cidr })
	return len(f.bans[projectID]) < before, nil
}

func (f *fakeBanStore) DeleteExpiredDBBans(_ context.Context, projectID string, now time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	before := len(f.bans[projectID])
	f.bans[projectID] = slices.DeleteFunc(slices.Clone(f.bans[projectID]), func(held domain.DBEndpointBan) bool { return !held.Active(now) })
	return before - len(f.bans[projectID]), nil
}

func (f *fakeBanStore) ProjectsWithExpiredDBBans(_ context.Context, now time.Time) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var projects []string
	for projectID, held := range f.bans {
		if slices.ContainsFunc(held, func(ban domain.DBEndpointBan) bool { return !ban.Active(now) }) {
			projects = append(projects, projectID)
		}
	}
	slices.Sort(projects)
	return projects, nil
}

func (f *fakeBanStore) DeleteDBBans(_ context.Context, projectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.bans, projectID)
	return nil
}

var _ storage.DBBanStore = (*fakeBanStore)(nil)

func banFlags(on bool) features.Flags {
	if on {
		return features.NewStatic(features.DBGuard)
	}
	return features.NewStatic()
}

func testBan(t *testing.T, project, cidr string, hours int) domain.DBEndpointBan {
	t.Helper()
	ban, err := domain.NewManualDBBan(project, cidr, hours, "scanner", "user-1", banTestNow)
	if err != nil {
		t.Fatalf("NewManualDBBan: %v", err)
	}
	return ban
}

// guardOn wires the bans onto a service built without them.
func guardOn(svc *DBEndpointService, flagOn bool, datapath string) *fakeBanStore {
	bans := newFakeBanStore()
	svc.UseBans(bans, banFlags(flagOn), datapath)
	svc.now = func() time.Time { return banTestNow }
	return bans
}

func (h *endpointHarness) publicSpec(t *testing.T) (specView, bool) {
	t.Helper()
	spec, ok := h.kube.PublicDBServices[endpointNamespace+"/"+domain.DBEndpointServiceName(domain.NewInfraNames(endpointProject))]
	return specView{ranges: spec.SourceRanges, deny: spec.DenySourceRanges, noNodePorts: spec.NoNodePorts}, ok
}

type specView struct {
	ranges      []string
	deny        bool
	noNodePorts bool
}

func (h *endpointHarness) openPublic(t *testing.T) {
	t.Helper()
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
}

func TestBansOffRendersServicesAsBeforeEvenWithBansStored(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, false, "cilium")
	bans.bans[endpointProject] = []domain.DBEndpointBan{testBan(t, endpointProject, "203.0.113.7", 2)}
	h.openPublic(t)
	if got, _ := h.publicSpec(t); got.ranges != nil || got.deny || got.noNodePorts {
		t.Fatalf("spec %+v: want the pre-flag Service", got)
	}
	ctx := context.Background()
	if _, err := h.svc.Bans(ctx, endpointProject); !errors.Is(err, ErrDBGuardOff) {
		t.Fatalf("Bans: want ErrDBGuardOff, got %v", err)
	}
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.8", 2)); !errors.Is(err, ErrDBGuardOff) {
		t.Fatalf("AddBan: want ErrDBGuardOff, got %v", err)
	}
	if _, err := h.svc.RemoveBan(ctx, endpointProject, "203.0.113.7/32"); !errors.Is(err, ErrDBGuardOff) {
		t.Fatalf("RemoveBan: want ErrDBGuardOff, got %v", err)
	}
}

func TestABanOnAnOpenPortIsRenderedAsADenyListAndRecorded(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	view, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, "203.0.113.7", 2))
	if err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	got, _ := h.publicSpec(t)
	if !slices.Equal(got.ranges, []string{"203.0.113.7/32"}) || !got.deny || !got.noNodePorts {
		t.Fatalf("spec %+v", got)
	}
	if view.Mode != domain.DBBanModeEnforced || len(view.Bans) != 1 || !view.PublicEnabled || view.Max != domain.MaxActiveDBBans {
		t.Fatalf("view %+v", view)
	}
	if stored, _ := bans.ListDBBans(context.Background(), endpointProject, banTestNow); len(stored) != 1 {
		t.Fatalf("stored %+v", stored)
	}
}

func TestABanPlacedBeforeThePortOpensIsOnTheServiceWhenItDoes(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	guardOn(h.svc, true, "cilium")
	if _, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	if h.serviceExists(t) {
		t.Fatal("blocking an address must not open the port")
	}
	h.openPublic(t)
	if got, _ := h.publicSpec(t); !got.deny || !slices.Equal(got.ranges, []string{"203.0.113.7/32"}) {
		t.Fatalf("spec %+v", got)
	}
}

func TestAnExpiredBanIsNotRendered(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	lapsed := testBan(t, endpointProject, "203.0.113.7", 1)
	lapsed.ExpiresAt = banTestNow
	bans.bans[endpointProject] = []domain.DBEndpointBan{lapsed}
	h.openPublic(t)
	if got, _ := h.publicSpec(t); got.ranges != nil || got.deny || got.noNodePorts {
		t.Fatalf("spec %+v", got)
	}
}

func TestTheOwnersAllowListWinsOverBans(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	lists := newFakeAllowListStore()
	both := features.NewStatic(features.DBAllowList, features.DBGuard)
	h.svc.UseSourceAllowList(lists, both)
	h.svc.UseBans(newFakeBanStore(), both, "cilium")
	h.svc.now = func() time.Time { return banTestNow }
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.0/24")); err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	h.openPublic(t)
	view, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 2))
	if err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	got, _ := h.publicSpec(t)
	if !slices.Equal(got.ranges, []string{"198.51.100.0/24"}) || got.deny {
		t.Fatalf("spec %+v: the allow list must be rendered, and not as a deny list", got)
	}
	if view.Mode != domain.DBBanModeStored || len(view.Bans) != 1 {
		t.Fatalf("view %+v", view)
	}
	if list, _ := lists.GetDBSourceAllowList(ctx, endpointProject); list.Access != domain.DBSourceAccessListed {
		t.Fatalf("allow list changed: %+v", list)
	}
}

func TestLiftingTheLastBanRemovesTheRangesAndTheDenyPolicy(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	ctx := context.Background()
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	view, err := h.svc.RemoveBan(ctx, endpointProject, "203.0.113.7/32")
	if err != nil {
		t.Fatalf("RemoveBan: %v", err)
	}
	got, _ := h.publicSpec(t)
	if got.deny || got.ranges != nil || len(view.Bans) != 0 {
		t.Fatalf("spec %+v, view %+v", got, view)
	}
}

func TestLiftingAnAddressThatIsNotBlockedIsNotFound(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	guardOn(h.svc, true, "cilium")
	if _, err := h.svc.RemoveBan(context.Background(), endpointProject, "203.0.113.7/32"); !errors.Is(err, ErrDBBanNotFound) {
		t.Fatalf("want ErrDBBanNotFound, got %v", err)
	}
}

func TestBansAreRefusedWithoutACiliumDatapath(t *testing.T) {
	for _, datapath := range []string{"", "kube-proxy"} {
		h := newEndpointHarness(t, "ACTIVE")
		bans := guardOn(h.svc, true, datapath)
		h.openPublic(t)
		if _, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); !errors.Is(err, ErrDBBanDatapath) {
			t.Fatalf("datapath %q: want ErrDBBanDatapath, got %v", datapath, err)
		}
		if stored, _ := bans.ListDBBans(context.Background(), endpointProject, banTestNow); len(stored) != 0 {
			t.Fatalf("datapath %q: a ban that cannot be enforced was stored: %+v", datapath, stored)
		}
		if got, _ := h.publicSpec(t); got.deny || got.ranges != nil {
			t.Fatalf("datapath %q: spec %+v", datapath, got)
		}
	}
}

// With bans already stored, a non-Cilium datapath must not open a port whose
// deny list would be read as an allow list.
func TestAStoredBanNeverReachesAServiceOnAnotherDatapath(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "")
	bans.bans[endpointProject] = []domain.DBEndpointBan{testBan(t, endpointProject, "203.0.113.7", 2)}
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrDBBanDatapath) {
		t.Fatalf("want ErrDBBanDatapath, got %v", err)
	}
	if h.serviceExists(t) {
		t.Fatal("a Service was created with a deny list a kube-proxy would read as an allow list")
	}
}

func TestABanTheServiceDoesNotTakeIsNotRecordedAndIsRolledBack(t *testing.T) {
	cases := map[string]func(h *endpointHarness){
		"ranges not taken": func(h *endpointHarness) { h.kube.SourceRangesReadBack = []string{"192.0.2.0/24"} },
		"deny not taken": func(h *endpointHarness) {
			notDeny := false
			h.kube.SourceDenyReadBack = &notDeny
		},
	}
	for name, spoil := range cases {
		h := newEndpointHarness(t, "ACTIVE")
		bans := guardOn(h.svc, true, "cilium")
		h.openPublic(t)
		spoil(h)
		_, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, "203.0.113.7", 2))
		if !errors.Is(err, ErrDBBanNotObserved) {
			t.Fatalf("%s: want ErrDBBanNotObserved, got %v", name, err)
		}
		if stored, _ := bans.ListDBBans(context.Background(), endpointProject, banTestNow); len(stored) != 0 {
			t.Fatalf("%s: recorded a ban nobody observed: %+v", name, stored)
		}
	}
}

func TestAFailedSaveRestoresTheServicesToTheRecordedBans(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	bans.saveErr = errors.New("store down")
	if _, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); err == nil {
		t.Fatal("want the save failure")
	}
	if got, _ := h.publicSpec(t); got.deny || got.ranges != nil {
		t.Fatalf("spec %+v: the Service keeps a ban that was never recorded", got)
	}
}

func TestTheLastSlotOfAFullListIsRefusedWhenEveryBanIsManual(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	for i := 0; i < domain.MaxActiveDBBans; i++ {
		ban := testBan(t, endpointProject, "198.51.100.1", 2)
		ban.CIDR = fmt.Sprintf("10.2.%d.%d/32", i/200, i%200+1)
		bans.bans[endpointProject] = append(bans.bans[endpointProject], ban)
	}
	if _, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); !errors.Is(err, domain.ErrDBBanLimit) {
		t.Fatalf("want ErrDBBanLimit, got %v", err)
	}
}

func TestEveryPublicServiceOfADocumentDBProjectCarriesTheDenyList(t *testing.T) {
	f := newMongoEndpointFixture(t, true)
	guardOn(f.svc, true, "cilium")
	ctx := context.Background()
	if _, err := f.svc.SetPublic(ctx, f.inst.ProjectID, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	if _, err := f.svc.AddBan(ctx, f.inst.ProjectID, testBan(t, f.inst.ProjectID, "203.0.113.7", 2)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	for _, name := range []string{domain.DBEndpointServiceName(f.inst.Infra), domain.DBEndpointMongoServiceName(f.inst.Infra)} {
		spec, ok := f.kube.PublicDBServices[f.inst.Namespace+"/"+name]
		if !ok || !spec.DenySourceRanges || !slices.Equal(spec.SourceRanges, []string{"203.0.113.7/32"}) {
			t.Errorf("%s: %+v", name, spec)
		}
	}
}

func TestAMySQLProjectsServiceCarriesTheDenyList(t *testing.T) {
	f := newMySQLEndpointFixture(t)
	guardOn(f.svc, true, "cilium")
	ctx := context.Background()
	if _, err := f.svc.SetPublic(ctx, f.inst.ProjectID, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	if _, err := f.svc.AddBan(ctx, f.inst.ProjectID, testBan(t, f.inst.ProjectID, "203.0.113.7", 2)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	spec := f.kube.PublicDBServices[f.inst.Namespace+"/"+f.inst.ProjectID+"-mysql-public"]
	if !spec.DenySourceRanges || !slices.Equal(spec.SourceRanges, []string{"203.0.113.7/32"}) {
		t.Fatalf("spec %+v", spec)
	}
}

func TestBansWaitForTheProjectLease(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	guardOn(h.svc, true, "cilium")
	claimer := newInProcessOperationClaimer()
	h.svc.claimer = claimer
	release, claimed, err := claimer.Claim(context.Background(), endpointProject, OperationDeletion)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	defer release()
	if _, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("AddBan: want ErrProjectOperationRunning, got %v", err)
	}
	if _, err := h.svc.RemoveBan(context.Background(), endpointProject, "203.0.113.7/32"); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("RemoveBan: want ErrProjectOperationRunning, got %v", err)
	}
}

func TestReleaseForgetsTheBans(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	ctx := context.Background()
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	if err := h.svc.Release(ctx, h.instance); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if stored, _ := bans.ListDBBans(ctx, endpointProject, banTestNow); len(stored) != 0 {
		t.Fatalf("bans outlived the project: %+v", stored)
	}
}

func TestBansViewReportsTheModeAndWhatIsBlocked(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	guardOn(h.svc, true, "cilium")
	view, err := h.svc.Bans(context.Background(), endpointProject)
	if err != nil || view.Mode != domain.DBBanModeEnforced || len(view.Bans) != 0 || view.PublicEnabled {
		t.Fatalf("view %+v, %v", view, err)
	}
	if _, err := h.svc.Bans(context.Background(), "proj-unknown"); err == nil {
		t.Fatal("an unknown project has no bans to show")
	}
}

func TestTheSweeperDropsLapsedBansAndRerendersTheServices(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	ctx := context.Background()
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 1)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.8", 5)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	h.svc.now = func() time.Time { return banTestNow.Add(2 * time.Hour) }
	if err := h.svc.SweepExpiredBans(ctx); err != nil {
		t.Fatalf("SweepExpiredBans: %v", err)
	}
	if got, _ := h.publicSpec(t); !slices.Equal(got.ranges, []string{"203.0.113.8/32"}) || !got.deny {
		t.Fatalf("spec %+v", got)
	}
	h.svc.now = func() time.Time { return banTestNow.Add(6 * time.Hour) }
	if err := h.svc.SweepExpiredBans(ctx); err != nil {
		t.Fatalf("SweepExpiredBans: %v", err)
	}
	if got, _ := h.publicSpec(t); got.deny || got.ranges != nil {
		t.Fatalf("spec %+v: the last ban lapsed", got)
	}
	if left := bans.bans[endpointProject]; len(left) != 0 {
		t.Fatalf("rows left %+v", left)
	}
}

func TestTheSweeperKeepsLapsedRowsWhenTheRenderFails(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	ctx := context.Background()
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 1)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	h.svc.now = func() time.Time { return banTestNow.Add(2 * time.Hour) }
	h.kube.EnsurePublicDBError = errors.New("api down")
	if err := h.svc.SweepExpiredBans(ctx); err == nil {
		t.Fatal("want the render failure")
	}
	if len(bans.bans[endpointProject]) != 1 {
		t.Fatal("the row went before the Service stopped carrying the ban; the next sweep could not retry")
	}
}

func TestTheSweeperSkipsAProjectThatIsBusy(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	lapsed := testBan(t, endpointProject, "203.0.113.7", 1)
	lapsed.ExpiresAt = banTestNow.Add(-time.Minute)
	bans.bans[endpointProject] = []domain.DBEndpointBan{lapsed}
	claimer := newInProcessOperationClaimer()
	h.svc.claimer = claimer
	release, _, _ := claimer.Claim(context.Background(), endpointProject, OperationDeletion)
	if err := h.svc.SweepExpiredBans(context.Background()); err != nil || len(bans.bans[endpointProject]) != 1 {
		t.Fatalf("a busy project must wait for the next sweep: %v, %+v", err, bans.bans[endpointProject])
	}
	release()
}

func TestTheSweeperDoesNothingWithoutABanStore(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	if err := h.svc.SweepExpiredBans(context.Background()); err != nil {
		t.Fatalf("SweepExpiredBans: %v", err)
	}
}

func TestTheSweeperDropsTheBansOfAProjectThatNoLongerExists(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	lapsed := testBan(t, "proj-gone", "203.0.113.7", 1)
	lapsed.ExpiresAt = banTestNow.Add(-time.Minute)
	bans.bans["proj-gone"] = []domain.DBEndpointBan{lapsed}
	if err := h.svc.SweepExpiredBans(context.Background()); err != nil || len(bans.bans["proj-gone"]) != 0 {
		t.Fatalf("%v, %+v", err, bans.bans["proj-gone"])
	}
}

// Switching the owner's choice must bring the stored bans in or out of the
// Services with it.
func TestChangingTheAllowListRendersOrHidesTheStoredBans(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	both := features.NewStatic(features.DBAllowList, features.DBGuard)
	h.svc.UseSourceAllowList(newFakeAllowListStore(), both)
	h.svc.UseBans(newFakeBanStore(), both, "cilium")
	h.svc.now = func() time.Time { return banTestNow }
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.0/24")); err != nil {
		t.Fatalf("list: %v", err)
	}
	h.openPublic(t)
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatalf("allow any: %v", err)
	}
	if got, _ := h.publicSpec(t); !got.deny || !slices.Equal(got.ranges, []string{"203.0.113.7/32"}) {
		t.Fatalf("allow any must now render the bans: %+v", got)
	}
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.0/24")); err != nil {
		t.Fatalf("list again: %v", err)
	}
	if got, _ := h.publicSpec(t); got.deny || !slices.Equal(got.ranges, []string{"198.51.100.0/24"}) {
		t.Fatalf("the owner's list must win again: %+v", got)
	}
}

type banLeader struct {
	leading bool
	err     error
}

func (l banLeader) IsLeader(context.Context) (bool, error) { return l.leading, l.err }

func lapsedBanFixture(t *testing.T) (*endpointHarness, *fakeBanStore) {
	t.Helper()
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	lapsed := testBan(t, endpointProject, "203.0.113.7", 1)
	lapsed.ExpiresAt = banTestNow.Add(-time.Minute)
	bans.bans[endpointProject] = []domain.DBEndpointBan{lapsed}
	return h, bans
}

func rowsLeft(bans *fakeBanStore) int {
	bans.mu.Lock()
	defer bans.mu.Unlock()
	return len(bans.bans[endpointProject])
}

func TestTheBanSweeperRunsOnTheLeaderOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		leader   banLeader
		wantGone bool
	}{
		"leader":     {banLeader{leading: true}, true},
		"not leader": {banLeader{}, false},
		"unknown":    {banLeader{err: errors.New("lock unreachable")}, false},
	} {
		h, bans := lapsedBanFixture(t)
		stop := h.svc.StartBanSweeper(context.Background(), tc.leader, 5*time.Millisecond)
		deadline := time.Now().Add(300 * time.Millisecond)
		for rowsLeft(bans) != 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		stop()
		if gone := rowsLeft(bans) == 0; gone != tc.wantGone {
			t.Errorf("%s: lapsed row gone = %v, want %v", name, gone, tc.wantGone)
		}
	}
}

func TestAFullListDropsItsOldestAutomaticBanForAnAdministratorsBan(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	for i := 0; i < domain.MaxActiveDBBans; i++ {
		ban := testBan(t, endpointProject, "198.51.100.1", 2)
		ban.CIDR = fmt.Sprintf("10.2.%d.%d/32", i/200, i%200+1)
		ban.CreatedAt = banTestNow.Add(time.Duration(i) * time.Second)
		ban.Origin = domain.DBBanOriginAuto
		bans.bans[endpointProject] = append(bans.bans[endpointProject], ban)
	}
	if _, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	held := bans.bans[endpointProject]
	if len(held) != domain.MaxActiveDBBans {
		t.Fatalf("holds %d bans, want the cap", len(held))
	}
	for _, ban := range held {
		if ban.CIDR == "10.2.0.1/32" {
			t.Fatal("the oldest automatic ban was kept")
		}
	}
}

func TestBanStoreFailuresAreReturnedAndNothingIsRendered(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	bans.listErr = errors.New("store down")
	ctx := context.Background()
	if _, err := h.svc.Bans(ctx, endpointProject); err == nil {
		t.Error("Bans: want the store failure")
	}
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); err == nil {
		t.Error("AddBan: want the store failure")
	}
	if _, err := h.svc.RemoveBan(ctx, endpointProject, "203.0.113.7/32"); err == nil {
		t.Error("RemoveBan: want the store failure")
	}
	if got, _ := h.publicSpec(t); got.deny {
		t.Fatalf("spec %+v", got)
	}
}

// A ban that lapses between the render and the delete must not leave a deny
// list with no row: one clock reading serves the whole sweep.
func TestTheSweepReadsTheClockOnceSoTheServiceMatchesTheRowsLeft(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	ctx := context.Background()
	lapsed := testBan(t, endpointProject, "203.0.113.7", 1)
	lapsed.ExpiresAt = banTestNow.Add(-time.Minute)
	soon := testBan(t, endpointProject, "203.0.113.8", 1)
	soon.ExpiresAt = banTestNow.Add(time.Minute)
	bans.bans[endpointProject] = []domain.DBEndpointBan{lapsed, soon}
	reads := 0
	h.svc.now = func() time.Time {
		reads++
		return banTestNow.Add(time.Duration(reads-1) * time.Hour)
	}
	if err := h.svc.SweepExpiredBans(ctx); err != nil {
		t.Fatalf("SweepExpiredBans: %v", err)
	}
	got, _ := h.publicSpec(t)
	var rows []string
	for _, ban := range bans.bans[endpointProject] {
		rows = append(rows, ban.CIDR)
	}
	if !slices.Equal(got.ranges, rows) || !got.deny {
		t.Fatalf("Service ranges %v (deny %v) but rows %v", got.ranges, got.deny, rows)
	}
}

// The flag turned off must not strand a deny list: lapsed bans still clear.
func TestTheSweepStillClearsALapsedDenyListWithTheFlagOff(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	ctx := context.Background()
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 1)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	h.svc.UseBans(bans, banFlags(false), "cilium")
	h.svc.now = func() time.Time { return banTestNow.Add(2 * time.Hour) }
	if err := h.svc.SweepExpiredBans(ctx); err != nil {
		t.Fatalf("SweepExpiredBans: %v", err)
	}
	if got, _ := h.publicSpec(t); got.deny || got.ranges != nil {
		t.Fatalf("spec %+v: the deny list outlived its ban", got)
	}
	if len(bans.bans[endpointProject]) != 0 {
		t.Fatalf("rows left %+v", bans.bans[endpointProject])
	}
}

func TestOpeningThePortWaitsForTheLeaseWhileOnlyBansAreOn(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	guardOn(h.svc, true, "cilium")
	claimer := newInProcessOperationClaimer()
	h.svc.claimer = claimer
	release, _, _ := claimer.Claim(context.Background(), endpointProject, OperationDeletion)
	defer release()
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("want ErrProjectOperationRunning, got %v", err)
	}
}

func TestBansAreRefusedForASuspendedOrganisation(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	guardOn(h.svc, true, "cilium")
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: endpointProject, OrgID: "org-suspended", Status: "ACTIVE"})
	h.svc.SetOrgGuard(orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"org-suspended": true}, nil
	}))
	ctx := context.Background()
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("AddBan: want ErrOrgSuspended, got %v", err)
	}
	if _, err := h.svc.RemoveBan(ctx, endpointProject, "203.0.113.7/32"); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("RemoveBan: want ErrOrgSuspended, got %v", err)
	}
}

func TestABanIsRefusedOnADatapathThatWouldReadItAsAnAllowList(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "kube-proxy")
	h.openPublic(t)
	_, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, "203.0.113.7", 2))
	if !errors.Is(err, ErrDBBanDatapath) {
		t.Fatalf("want ErrDBBanDatapath, got %v", err)
	}
	if stored, _ := bans.ListDBBans(context.Background(), endpointProject, banTestNow); len(stored) != 0 {
		t.Fatalf("stored %d bans on a refused datapath", len(stored))
	}
}

// A project's Services are changed one after another; one that refuses leaves the others as they were recorded.
func TestABanOneOfTheProjectsServicesRefusesLeavesNoneCarryingIt(t *testing.T) {
	f := newMongoEndpointFixture(t, true)
	bans := guardOn(f.svc, true, "cilium")
	ctx := context.Background()
	if _, err := f.svc.SetPublic(ctx, f.inst.ProjectID, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	f.kube.EnsurePublicDBFailOnce = domain.DBEndpointMongoServiceName(f.inst.Infra)
	if _, err := f.svc.AddBan(ctx, f.inst.ProjectID, testBan(t, f.inst.ProjectID, "203.0.113.7", 2)); err == nil {
		t.Fatal("want the refused Service reported")
	}
	for _, name := range []string{domain.DBEndpointServiceName(f.inst.Infra), domain.DBEndpointMongoServiceName(f.inst.Infra)} {
		if spec := f.kube.PublicDBServices[f.inst.Namespace+"/"+name]; spec.DenySourceRanges || spec.SourceRanges != nil {
			t.Errorf("%s still carries a ban nobody recorded: %+v", name, spec)
		}
	}
	if stored, _ := bans.ListDBBans(ctx, f.inst.ProjectID, banTestNow); len(stored) != 0 {
		t.Fatalf("recorded %+v", stored)
	}
}

// A deny annotation left on the Service after the last ban is lifted would hold the address out for good.
func TestLiftingTheLastBanIsReadBackAndKeptWhenTheDenyPolicyStays(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	bans := guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	ctx := context.Background()
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	stillDeny := true
	h.kube.SourceDenyReadBack = &stillDeny
	if _, err := h.svc.RemoveBan(ctx, endpointProject, "203.0.113.7/32"); !errors.Is(err, ErrDBBanNotObserved) {
		t.Fatalf("want ErrDBBanNotObserved, got %v", err)
	}
	if stored, _ := bans.ListDBBans(ctx, endpointProject, banTestNow); len(stored) != 1 {
		t.Fatalf("the row was dropped while the Service still denies: %+v", stored)
	}
}

// While the owner's list wins nothing is rendered, so only the early check keeps a ban that could not be
// enforced from being stored for the day the list is lifted.
func TestABanBehindTheOwnersAllowListIsRefusedWithoutACiliumDatapath(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	both := features.NewStatic(features.DBAllowList, features.DBGuard)
	h.svc.UseSourceAllowList(newFakeAllowListStore(), both)
	bans := newFakeBanStore()
	h.svc.UseBans(bans, both, "")
	h.svc.now = func() time.Time { return banTestNow }
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.0/24")); err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, "203.0.113.7", 2)); !errors.Is(err, ErrDBBanDatapath) {
		t.Fatalf("want ErrDBBanDatapath, got %v", err)
	}
	if stored, _ := bans.ListDBBans(ctx, endpointProject, banTestNow); len(stored) != 0 {
		t.Fatalf("stored %+v", stored)
	}
}

func TestBansAreOffWhileNoBanStoreIsWired(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.svc.UseBans(nil, banFlags(true), "cilium")
	if _, err := h.svc.Bans(context.Background(), endpointProject); !errors.Is(err, ErrDBGuardOff) {
		t.Fatalf("want ErrDBGuardOff, got %v", err)
	}
}

func TestAnAutomaticBanIsRenderedLikeAnAdminsAndMarkedAuto(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	guardOn(h.svc, true, "cilium")
	h.openPublic(t)
	ban, err := domain.NewAutoDBBan(endpointProject, netip.MustParseAddr("203.0.113.9"), domain.DBBanReasonConnectionFlood, 1, "700 new connections in 5m0s", banTestNow)
	if err != nil {
		t.Fatal(err)
	}
	view, err := h.svc.AddBan(context.Background(), endpointProject, ban)
	if err != nil {
		t.Fatalf("AddBan: %v", err)
	}
	got, _ := h.publicSpec(t)
	if !slices.Equal(got.ranges, []string{"203.0.113.9/32"}) || !got.deny {
		t.Fatalf("spec %+v", got)
	}
	if len(view.Bans) != 1 || view.Bans[0].Origin != domain.DBBanOriginAuto || view.Bans[0].Reason != domain.DBBanReasonConnectionFlood {
		t.Fatalf("view %+v", view.Bans)
	}
}
