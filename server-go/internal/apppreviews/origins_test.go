package apppreviews

import (
	"context"
	"errors"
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
