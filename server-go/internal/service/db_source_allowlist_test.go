package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fakeAllowListStore keeps each project's choice in memory.
type fakeAllowListStore struct {
	getErr  error
	setErr  error
	mu      sync.Mutex
	lists   map[string]domain.DBSourceAllowList
	deletes []string
}

func newFakeAllowListStore() *fakeAllowListStore {
	return &fakeAllowListStore{lists: map[string]domain.DBSourceAllowList{}}
}

func (f *fakeAllowListStore) GetDBSourceAllowList(_ context.Context, projectID string) (domain.DBSourceAllowList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return domain.DBSourceAllowList{}, f.getErr
	}
	if list, ok := f.lists[projectID]; ok {
		return list, nil
	}
	return domain.DBSourceAllowList{ProjectID: projectID}, nil
}

func (f *fakeAllowListStore) SetDBSourceAllowList(_ context.Context, list domain.DBSourceAllowList) (domain.DBSourceAllowList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setErr != nil {
		return domain.DBSourceAllowList{}, f.setErr
	}
	f.lists[list.ProjectID] = list
	return list, nil
}

func (f *fakeAllowListStore) DeleteDBSourceAllowList(_ context.Context, projectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.lists, projectID)
	f.deletes = append(f.deletes, projectID)
	return nil
}

var _ storage.DBSourceAllowListStore = (*fakeAllowListStore)(nil)

func allowListFlags(on bool) features.Flags {
	if on {
		return features.NewStatic(features.DBAllowList)
	}
	return features.NewStatic()
}

func mustAllowList(t *testing.T, allowAny bool, sources ...string) domain.DBSourceAllowList {
	t.Helper()
	list, err := domain.ParseDBSourceAllowList(allowAny, sources)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return list
}

func (h *endpointHarness) withAllowList(on bool) *fakeAllowListStore {
	lists := newFakeAllowListStore()
	h.svc.UseSourceAllowList(lists, allowListFlags(on))
	return lists
}

func (h *endpointHarness) publicSpecRanges(t *testing.T) ([]string, bool) {
	t.Helper()
	spec, ok := h.kube.PublicDBServices[endpointNamespace+"/"+domain.DBEndpointServiceName(domain.NewInfraNames(endpointProject))]
	if !ok {
		t.Fatal("no public Service")
	}
	return spec.SourceRanges, spec.NoNodePorts
}

func TestAllowListOffRendersServicesAsBefore(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(false)
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	if ranges, noNodePorts := h.publicSpecRanges(t); ranges != nil || noNodePorts {
		t.Fatalf("ranges %v, noNodePorts %v: want the pre-flag Service", ranges, noNodePorts)
	}
	if _, err := h.svc.SetAllowedSources(context.Background(), endpointProject, mustAllowList(t, true)); !errors.Is(err, ErrDBAllowListOff) {
		t.Fatalf("want ErrDBAllowListOff, got %v", err)
	}
}

func TestOpeningThePortNeedsAChoiceFirst(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrDBAllowListNotChosen) {
		t.Fatalf("want ErrDBAllowListNotChosen, got %v", err)
	}
	if h.serviceExists(t) {
		t.Fatal("no Service may exist before the Admin chooses who may connect")
	}
	if endpoint, _ := h.store.GetDatabaseEndpoint(context.Background(), endpointProject); endpoint.Port != 0 {
		t.Fatalf("no port may be taken for a refused open, got %d", endpoint.Port)
	}
}

func TestAListChosenBeforeOpeningIsOnTheService(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	lists := h.withAllowList(true)
	ctx := context.Background()
	view, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.7"))
	if err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	if view.Access != domain.DBSourceAccessListed || view.PublicEnabled || view.Max != domain.MaxDBAllowedSources {
		t.Fatalf("view %+v", view)
	}
	if h.serviceExists(t) {
		t.Fatal("choosing a list must not open the port")
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	ranges, noNodePorts := h.publicSpecRanges(t)
	if !slices.Equal(ranges, []string{"198.51.100.7/32"}) || !noNodePorts {
		t.Fatalf("ranges %v, noNodePorts %v", ranges, noNodePorts)
	}
	if got, _ := lists.GetDBSourceAllowList(ctx, endpointProject); got.Access != domain.DBSourceAccessListed {
		t.Fatalf("stored %+v", got)
	}
}

func TestChangingTheListOfAnOpenPortReachesTheServiceBeforeItIsRecorded(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	lists := h.withAllowList(true)
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatalf("allow any: %v", err)
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	if ranges, noNodePorts := h.publicSpecRanges(t); ranges != nil || !noNodePorts {
		t.Fatalf("allow any: ranges %v, noNodePorts %v", ranges, noNodePorts)
	}
	view, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "203.0.113.0/24"))
	if err != nil {
		t.Fatalf("narrow: %v", err)
	}
	if ranges, _ := h.publicSpecRanges(t); !slices.Equal(ranges, []string{"203.0.113.0/24"}) {
		t.Fatalf("Service ranges %v", ranges)
	}
	if !view.PublicEnabled || !slices.Equal(view.Sources, []string{"203.0.113.0/24"}) {
		t.Fatalf("view %+v", view)
	}

	h.kube.SourceRangesReadBack = []string{"192.0.2.0/24"}
	_, err = h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.0/24"))
	if !errors.Is(err, ErrDBAllowListNotObserved) {
		t.Fatalf("want ErrDBAllowListNotObserved, got %v", err)
	}
	if got, _ := lists.GetDBSourceAllowList(ctx, endpointProject); !slices.Equal(got.Sources, []string{"203.0.113.0/24"}) {
		t.Fatalf("an unconfirmed list must not be recorded, stored %+v", got)
	}
}

func TestAPausedProjectRecordsTheListAndItsResumeRendersIt(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatalf("allow any: %v", err)
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	h.instance.Status = "PAUSED"
	if err := h.svc.Withdraw(ctx, h.instance); err != nil {
		t.Fatalf("Withdraw: %v", err)
	}
	h.kube.Calls = nil
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.7")); err != nil {
		t.Fatalf("SetAllowedSources while paused: %v", err)
	}
	for _, call := range h.kube.Calls {
		if strings.HasPrefix(call, "EnsurePublicDBService") {
			t.Fatalf("a paused project has no Service to change, got %s", call)
		}
	}
	h.instance.Status = "ACTIVE"
	if err := h.svc.Publish(ctx, h.instance); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if ranges, _ := h.publicSpecRanges(t); !slices.Equal(ranges, []string{"198.51.100.7/32"}) {
		t.Fatalf("resumed with %v", ranges)
	}
}

func TestAPortOpenedBeforeTheFlagStaysOpenToAnyAddress(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(false)
	ctx := context.Background()
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	h.withAllowList(true)
	if err := h.svc.Publish(ctx, h.instance); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if ranges, noNodePorts := h.publicSpecRanges(t); ranges != nil || !noNodePorts {
		t.Fatalf("ranges %v, noNodePorts %v", ranges, noNodePorts)
	}
	view, err := h.svc.AllowedSources(ctx, endpointProject)
	if err != nil || view.Access != domain.DBSourceAccessUnset || !view.PublicEnabled {
		t.Fatalf("view %+v, %v", view, err)
	}
}

func TestReleaseForgetsTheAllowList(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	lists := h.withAllowList(true)
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatalf("allow any: %v", err)
	}
	if err := h.svc.Release(ctx, h.instance); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if !slices.Contains(lists.deletes, endpointProject) {
		t.Fatal("the allow-list must go with the project")
	}
}

func TestChangingTheListWaitsForTheProjectLease(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	claimer := newInProcessOperationClaimer()
	h.svc.claimer = claimer
	release, claimed, err := claimer.Claim(context.Background(), endpointProject, OperationPause)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	defer release()
	if _, err := h.svc.SetAllowedSources(context.Background(), endpointProject, mustAllowList(t, true)); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("want ErrProjectOperationRunning, got %v", err)
	}
}

func TestEveryPublicServiceOfADocumentDBProjectCarriesTheList(t *testing.T) {
	f := newMongoEndpointFixture(t, true)
	f.svc.UseSourceAllowList(newFakeAllowListStore(), allowListFlags(true))
	ctx := context.Background()
	if _, err := f.svc.SetAllowedSources(ctx, f.inst.ProjectID, mustAllowList(t, false, "2001:db8::/32", "198.51.100.0/24")); err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	if _, err := f.svc.SetPublic(ctx, f.inst.ProjectID, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	for _, name := range []string{domain.DBEndpointServiceName(domain.NewInfraNames(f.inst.ProjectID)), domain.DBEndpointMongoServiceName(domain.NewInfraNames(f.inst.ProjectID))} {
		spec, ok := f.kube.PublicDBServices[f.inst.Namespace+"/"+name]
		if !ok || !slices.Equal(spec.SourceRanges, []string{"198.51.100.0/24", "2001:db8::/32"}) || !spec.NoNodePorts {
			t.Errorf("%s: %+v", name, spec)
		}
	}
}

func TestAMySQLProjectsServiceCarriesTheList(t *testing.T) {
	f := newMySQLEndpointFixture(t)
	f.svc.UseSourceAllowList(newFakeAllowListStore(), allowListFlags(true))
	ctx := context.Background()
	if _, err := f.svc.SetAllowedSources(ctx, f.inst.ProjectID, mustAllowList(t, false, "198.51.100.0/24")); err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	if _, err := f.svc.SetPublic(ctx, f.inst.ProjectID, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	spec := f.kube.PublicDBServices[f.inst.Namespace+"/"+f.inst.ProjectID+"-mysql-public"]
	if !slices.Equal(spec.SourceRanges, []string{"198.51.100.0/24"}) || !spec.NoNodePorts {
		t.Fatalf("spec %+v", spec)
	}
}

// An open racing a list change could render the list it read before the change.
func TestOpeningThePortWaitsForTheProjectLeaseWhileAllowListsAreOn(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	claimer := newInProcessOperationClaimer()
	h.svc.claimer = claimer
	if _, err := h.svc.SetAllowedSources(context.Background(), endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatalf("allow any: %v", err)
	}
	release, claimed, err := claimer.Claim(context.Background(), endpointProject, OperationAllowList)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	defer release()
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("want ErrProjectOperationRunning, got %v", err)
	}
}

// An open publishes, so it takes the lease even with the flags off: it must not
// write a record after an isolation's clear (EXC-925).
func TestOpeningThePortTakesTheLeaseEvenWhileAllowListsAreOff(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(false)
	claimer := newInProcessOperationClaimer()
	h.svc.claimer = claimer
	release, _, _ := claimer.Claim(context.Background(), endpointProject, OperationPause)
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("SetPublic during another operation = %v, want ErrProjectOperationRunning", err)
	}
	release()
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); err != nil {
		t.Fatalf("SetPublic once the lease is free: %v", err)
	}
}

// A flag rollback must not open a port its Admin restricted.
func TestAStoredListStaysOnTheServiceWhenTheFlagIsTurnedOff(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	lists := h.withAllowList(true)
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.7")); err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	h.svc.UseSourceAllowList(lists, allowListFlags(false))
	if err := h.svc.Publish(ctx, h.instance); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if ranges, noNodePorts := h.publicSpecRanges(t); !slices.Equal(ranges, []string{"198.51.100.7/32"}) || !noNodePorts {
		t.Fatalf("after rollback: ranges %v, noNodePorts %v", ranges, noNodePorts)
	}
}

func TestAFailedChangePutsThePreviousListBack(t *testing.T) {
	f := newMongoEndpointFixture(t, true)
	lists := newFakeAllowListStore()
	f.svc.UseSourceAllowList(lists, allowListFlags(true))
	ctx := context.Background()
	if _, err := f.svc.SetAllowedSources(ctx, f.inst.ProjectID, mustAllowList(t, false, "198.51.100.7")); err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	if _, err := f.svc.SetPublic(ctx, f.inst.ProjectID, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	f.kube.SourceRangesReadBack = []string{"192.0.2.0/24"}
	if _, err := f.svc.SetAllowedSources(ctx, f.inst.ProjectID, mustAllowList(t, true)); !errors.Is(err, ErrDBAllowListNotObserved) {
		t.Fatalf("want ErrDBAllowListNotObserved, got %v", err)
	}
	f.kube.SourceRangesReadBack = nil
	for _, name := range []string{domain.DBEndpointServiceName(domain.NewInfraNames(f.inst.ProjectID)), domain.DBEndpointMongoServiceName(domain.NewInfraNames(f.inst.ProjectID))} {
		if spec := f.kube.PublicDBServices[f.inst.Namespace+"/"+name]; !slices.Equal(spec.SourceRanges, []string{"198.51.100.7/32"}) {
			t.Errorf("%s left with %v after a failed change", name, spec.SourceRanges)
		}
	}
}

func TestAChangeReportsThePreviousChoiceReadUnderTheLease(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatalf("allow any: %v", err)
	}
	view, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.7"))
	if err != nil || view.PreviousAccess != domain.DBSourceAccessAny || len(view.PreviousSources) != 0 {
		t.Fatalf("view %+v, %v", view, err)
	}
}

func TestAllowListRefusalsAndStoreFailures(t *testing.T) {
	ctx := context.Background()
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(false)
	if _, err := h.svc.AllowedSources(ctx, endpointProject); !errors.Is(err, ErrDBAllowListOff) {
		t.Errorf("flag off read: %v", err)
	}

	lists := h.withAllowList(true)
	if _, err := h.svc.AllowedSources(ctx, "proj-unknown"); err == nil {
		t.Error("an unknown project has no allow-list")
	}
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, domain.DBSourceAllowList{}); !errors.Is(err, domain.ErrInvalidDBSourceAllowList) {
		t.Errorf("unset is not a choice: %v", err)
	}
	if _, err := h.svc.SetAllowedSources(ctx, "proj-unknown", mustAllowList(t, true)); err == nil {
		t.Error("an unknown project cannot be changed")
	}

	boom := errors.New("store down")
	lists.getErr = boom
	if _, err := h.svc.AllowedSources(ctx, endpointProject); !errors.Is(err, boom) {
		t.Errorf("read failure: %v", err)
	}
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); !errors.Is(err, boom) {
		t.Errorf("previous read failure: %v", err)
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); !errors.Is(err, boom) {
		t.Errorf("open with an unreadable choice: %v", err)
	}
	if err := h.svc.Publish(ctx, h.instance); err != nil && !errors.Is(err, boom) {
		t.Errorf("publish: %v", err)
	}

	lists.getErr = nil
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatalf("allow any: %v", err)
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	lists.setErr = boom
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.7")); !errors.Is(err, boom) {
		t.Errorf("record failure: %v", err)
	}
	if ranges, _ := h.publicSpecRanges(t); ranges != nil {
		t.Errorf("a change that was not recorded is put back, got %v", ranges)
	}
}

func TestAllowListChangeNeedsTheLeaseStore(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	h.svc.claimer = failingClaimer{err: errors.New("lease store down")}
	if _, err := h.svc.SetAllowedSources(context.Background(), endpointProject, mustAllowList(t, true)); err == nil || !strings.Contains(err.Error(), "lease store down") {
		t.Fatalf("got %v", err)
	}
}
