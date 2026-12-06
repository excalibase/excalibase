package apppreviews

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// fakeOrigins is the project's CORS list as the service sees it: origins by owner.
type fakeOrigins struct {
	mu       sync.Mutex
	listed   map[string]string
	added    []string
	released []string
	addErr   error
	relErr   error
	listErr  error
	owners   []OriginOwner
	// allOwners makes ListOwners answer every owner whatever the prefix, as a careless store would.
	allOwners bool
	corsList  []string
	readErr   error
	reads     int
}

func (f *fakeOrigins) AddCorsOrigin(_ context.Context, _, origin, owner string) (bool, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.addErr != nil {
		return false, nil, f.addErr
	}
	if f.listed == nil {
		f.listed = map[string]string{}
	}
	f.listed[owner] = origin
	f.added = append(f.added, origin)
	return true, nil, nil
}

func (f *fakeOrigins) ReleaseAppCorsOrigins(_ context.Context, _, owner string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.relErr != nil {
		return nil, f.relErr
	}
	f.released = append(f.released, owner)
	delete(f.listed, owner)
	f.owners = slices.DeleteFunc(f.owners, func(o OriginOwner) bool { return o.Owner == owner })
	return nil, nil
}

func serviceWithOrigins(store *fakeStore, origins *fakeOrigins) *Service {
	return NewService(store, &fakeApps{name: "web"}, &fakeTeardown{}, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Origins: origins,
			Now: func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }})
}

func readyPreview() *Preview {
	return &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject, Hostname: "pv-abc-1.apps.test", Status: StatusReady}
}

func TestAllowAPIAccess_AddsTheExactOriginOfThePreviewUnderItsOwnKey(t *testing.T) {
	origins := &fakeOrigins{}
	service := serviceWithOrigins(&fakeStore{held: readyPreview()}, origins)
	if err := service.AllowAPIAccess(context.Background(), testProject, testApp, "pv1", true); err != nil {
		t.Fatal(err)
	}
	if len(origins.added) != 1 || origins.added[0] != "https://pv-abc-1.apps.test" {
		t.Fatalf("added %v", origins.added)
	}
	if origins.listed["app-preview-pv1"] != "https://pv-abc-1.apps.test" {
		t.Fatalf("the origin is not owned by the preview: %v", origins.listed)
	}
}

func TestAllowAPIAccess_OffReleasesWhatThePreviewHolds(t *testing.T) {
	origins := &fakeOrigins{listed: map[string]string{"app-preview-pv1": "https://pv-abc-1.apps.test"}}
	service := serviceWithOrigins(&fakeStore{held: readyPreview()}, origins)
	if err := service.AllowAPIAccess(context.Background(), testProject, testApp, "pv1", false); err != nil {
		t.Fatal(err)
	}
	if len(origins.listed) != 0 || len(origins.added) != 0 {
		t.Fatalf("listed %v added %v", origins.listed, origins.added)
	}
}

// A preview that is on its way out never takes an origin: the removal's release would already have passed.
func TestAllowAPIAccess_NeverAddsForAPreviewBeingRemoved(t *testing.T) {
	origins := &fakeOrigins{}
	going := readyPreview()
	going.Status = StatusRemoving
	err := serviceWithOrigins(&fakeStore{held: going}, origins).AllowAPIAccess(context.Background(), testProject, testApp, "pv1", true)
	if !errors.Is(err, ErrRemoving) || len(origins.added) != 0 {
		t.Fatalf("err %v added %v", err, origins.added)
	}
	if err := serviceWithOrigins(&fakeStore{}, origins).AllowAPIAccess(context.Background(), testProject, testApp, "gone", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing preview: %v", err)
	}
}

// A removal that lands between the check and the add must not leave the origin behind.
func TestAllowAPIAccess_ARemovalDuringTheAddTakesTheOriginBack(t *testing.T) {
	origins := &fakeOrigins{}
	going := readyPreview()
	going.Status = StatusRemoving
	store := &fakeStore{getSeq: []*Preview{readyPreview(), going}}
	err := serviceWithOrigins(store, origins).AllowAPIAccess(context.Background(), testProject, testApp, "pv1", true)
	if !errors.Is(err, ErrRemoving) {
		t.Fatalf("err = %v", err)
	}
	if len(origins.listed) != 0 || len(origins.released) != 1 {
		t.Fatalf("the origin outlived the removal: listed %v released %v", origins.listed, origins.released)
	}
}

func TestAllowAPIAccess_WithNoCorsListWiredRefusesToGrant(t *testing.T) {
	service := NewService(&fakeStore{held: readyPreview()}, &fakeApps{name: "web"}, &fakeTeardown{}, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50})
	if err := service.AllowAPIAccess(context.Background(), testProject, testApp, "pv1", true); err == nil {
		t.Fatal("API access was granted with no CORS list to grant it in")
	}
}

func TestWithdrawAPIAccess_ReleasesEveryPreviewOfTheApp(t *testing.T) {
	origins := &fakeOrigins{listed: map[string]string{"app-preview-a": "https://a", "app-preview-b": "https://b"}}
	store := &fakeStore{listed: []*Preview{{ID: "a", Status: StatusReady}, {ID: "b", Status: StatusBuilding}}}
	if err := serviceWithOrigins(store, origins).WithdrawAPIAccess(context.Background(), testProject, testApp); err != nil {
		t.Fatal(err)
	}
	if len(origins.listed) != 0 || len(origins.released) != 2 {
		t.Fatalf("listed %v released %v", origins.listed, origins.released)
	}
}

func TestWithdrawAPIAccess_ARefusedReleaseIsAnErrorNotSilence(t *testing.T) {
	origins := &fakeOrigins{relErr: errors.New("cors store down")}
	store := &fakeStore{listed: []*Preview{{ID: "a", Status: StatusReady}}}
	if err := serviceWithOrigins(store, origins).WithdrawAPIAccess(context.Background(), testProject, testApp); err == nil {
		t.Fatal("a release that failed reported success")
	}
}

// Every way a preview goes ends in finishRemoval, so the origin can never outlive the preview.
func TestRemoval_TakesThePreviewsOriginOffTheListBeforeTheRowGoes(t *testing.T) {
	for name, remove := range map[string]func(*Service) error{
		"remove":    func(s *Service) error { return s.Remove(context.Background(), testProject, testApp, "pv1") },
		"on demand": func(s *Service) error { return s.RemoveOnRequest(context.Background(), testProject, testApp, "pv1") },
	} {
		origins := &fakeOrigins{listed: map[string]string{"app-preview-pv1": "https://pv-abc-1.apps.test"}}
		store := &fakeStore{held: readyPreview()}
		if err := remove(serviceWithOrigins(store, origins)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(origins.listed) != 0 || len(store.deleted) != 1 {
			t.Errorf("%s: listed %v deleted %v", name, origins.listed, store.deleted)
		}
	}
}

func TestRemoval_AnOriginThatCannotBeReleasedKeepsTheRow(t *testing.T) {
	origins := &fakeOrigins{relErr: errors.New("cors store down"), listed: map[string]string{"app-preview-pv1": "https://pv-abc-1.apps.test"}}
	store := &fakeStore{held: readyPreview()}
	if err := serviceWithOrigins(store, origins).Remove(context.Background(), testProject, testApp, "pv1"); err == nil {
		t.Fatal("a removal that left the origin reported success")
	}
	if len(store.deleted) != 0 {
		t.Fatalf("the row went while its origin stayed: %v", store.deleted)
	}
}

// ListOwners answers the CORS owners with the prefix, as the platform store does.
func (f *fakeOrigins) ListOwners(_ context.Context, prefix string) ([]OriginOwner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var found []OriginOwner
	for _, owner := range f.owners {
		if f.allOwners || strings.HasPrefix(owner.Owner, prefix) {
			found = append(found, owner)
		}
	}
	return found, nil
}

// A crash between the release and the row's delete, or a grant that raced a removal, can leave an origin no row owns;
// the sweep takes those back and leaves every owner that has a row, and every owner that is not a preview's.
func TestSweep_ReleasesCorsOwnersThatHaveNoPreviewRow(t *testing.T) {
	origins := &fakeOrigins{owners: []OriginOwner{
		{ProjectID: testProject, Owner: "app-preview-orphan"},
		{ProjectID: testProject, Owner: "app-preview-pv1"},
		{ProjectID: testProject, Owner: "app-someapp"},
	}}
	store := &fakeStore{inProject: []*Preview{{ID: "pv1", ProjectID: testProject, Status: StatusReady}}}
	report := serviceWithOrigins(store, origins).Sweep(context.Background())
	if !slices.Equal(origins.released, []string{"app-preview-orphan"}) {
		t.Fatalf("released %v", origins.released)
	}
	if report.Failed != 0 {
		t.Fatalf("report %+v", report)
	}
}

func TestSweep_AnOwnerListThatCannotBeReadIsAFailureNotASilentPass(t *testing.T) {
	origins := &fakeOrigins{listErr: errors.New("db down")}
	if report := serviceWithOrigins(&fakeStore{}, origins).Sweep(context.Background()); report.Failed != 1 {
		t.Fatalf("report %+v", report)
	}
}

func TestSweep_AFailedOrphanReleaseIsCountedAndTheRestAreStillTried(t *testing.T) {
	origins := &fakeOrigins{relErr: errors.New("cors store down"), owners: []OriginOwner{
		{ProjectID: testProject, Owner: "app-preview-a"}, {ProjectID: testProject, Owner: "app-preview-b"}}}
	if report := serviceWithOrigins(&fakeStore{}, origins).Sweep(context.Background()); report.Failed != 2 {
		t.Fatalf("report %+v", report)
	}
}

// An owner that is an app's own, not a preview's, is never the sweep's to release, whatever the store answers.
func TestSweep_NeverReleasesAnOwnerThatIsNotAPreviews(t *testing.T) {
	origins := &fakeOrigins{allOwners: true, owners: []OriginOwner{{ProjectID: testProject, Owner: "app-web"}}}
	serviceWithOrigins(&fakeStore{}, origins).Sweep(context.Background())
	if len(origins.released) != 0 {
		t.Fatalf("released %v", origins.released)
	}
}

// GetCorsOrigins counts its reads: a list asks once, however many previews it holds.
func (f *fakeOrigins) GetCorsOrigins(context.Context, string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.readErr != nil {
		return nil, f.readErr
	}
	return slices.Clone(f.corsList), nil
}

func TestList_SaysPerPreviewWhetherItsOriginIsOnTheCorsListWithOneRead(t *testing.T) {
	origins := &fakeOrigins{corsList: []string{"https://pv-a-1.apps.test", "https://other.example.com"}}
	store := &fakeStore{listed: []*Preview{
		{ID: "a", Hostname: "pv-a-1.apps.test", Status: StatusReady},
		{ID: "b", Hostname: "pv-b-1.apps.test", Status: StatusReady},
		{ID: "c", Hostname: "pv-c-1.apps.test", Status: StatusBuilding},
	}}
	previews, err := serviceWithOrigins(store, origins).List(context.Background(), testProject, testApp)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{previews[0].APIAccess, previews[1].APIAccess, previews[2].APIAccess}
	if !slices.Equal(got, []string{APIAccessApplied, APIAccessNotApplied, APIAccessNotApplied}) {
		t.Fatalf("api access %v", got)
	}
	if origins.reads != 1 {
		t.Fatalf("%d reads of the CORS list for one list call", origins.reads)
	}
}

// What cannot be read is not guessed: the field stays empty and the list still answers.
func TestList_ACorsListThatCannotBeReadLeavesTheFieldEmptyAndStillLists(t *testing.T) {
	origins := &fakeOrigins{readErr: errors.New("db down")}
	store := &fakeStore{listed: []*Preview{{ID: "a", Hostname: "pv-a-1.apps.test", Status: StatusReady}}}
	previews, err := serviceWithOrigins(store, origins).List(context.Background(), testProject, testApp)
	if err != nil || len(previews) != 1 || previews[0].APIAccess != "" {
		t.Fatalf("%+v %v", previews, err)
	}
}

func TestList_WithNoPreviewsReadsNoCorsList(t *testing.T) {
	origins := &fakeOrigins{}
	if _, err := serviceWithOrigins(&fakeStore{}, origins).List(context.Background(), testProject, testApp); err != nil {
		t.Fatal(err)
	}
	if origins.reads != 0 {
		t.Fatalf("%d reads for an empty list", origins.reads)
	}
}
