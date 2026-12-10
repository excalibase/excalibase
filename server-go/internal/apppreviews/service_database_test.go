package apppreviews

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-660: every way a preview goes drops its read-only database login, and an Admin turning the setting off takes
// it from every preview of the app now.

type fakeForgetter struct {
	forgotten []string
	err       error
}

func (f *fakeForgetter) ForgetDatabase(_ context.Context, preview *apphost.App) error {
	f.forgotten = append(f.forgotten, preview.ID)
	return f.err
}

func serviceWithDatabase(store *fakeStore, apps *fakeApps, teardown *fakeTeardown, database *fakeDatabase, forget *fakeForgetter) *Service {
	return NewService(store, apps, teardown, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Database: database, Forget: forget,
			Now: func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }})
}

func TestRemoval_DropsThePreviewsDatabaseLoginBeforeItsAppAndRowGo(t *testing.T) {
	for name, remove := range map[string]func(*Service) error{
		"remove":    func(s *Service) error { return s.Remove(context.Background(), testProject, testApp, "pv1") },
		"on demand": func(s *Service) error { return s.RemoveOnRequest(context.Background(), testProject, testApp, "pv1") },
		"by number": func(s *Service) error { return s.RemoveByNumber(context.Background(), testProject, testApp, 5) },
		"all of":    func(s *Service) error { return s.RemoveAllOf(context.Background(), testProject, testApp) },
	} {
		held := readyPreview()
		held.Number = 5
		store := &fakeStore{held: held, listed: []*Preview{held}}
		database := &fakeDatabase{}
		if err := remove(serviceWithDatabase(store, &fakeApps{name: "web"}, &fakeTeardown{}, database, &fakeForgetter{})); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if fmt.Sprint(database.revoked) != "[pv1]" || len(store.deleted) != 1 {
			t.Errorf("%s: revoked %v, deleted %v", name, database.revoked, store.deleted)
		}
	}
}

func TestRemoval_ALoginThatCannotBeDroppedKeepsTheRowButStillStopsThePreview(t *testing.T) {
	store := &fakeStore{held: readyPreview()}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", PreviewOf: testApp}}}
	teardown := &fakeTeardown{}
	database := &fakeDatabase{revokeErr: errors.New("the database refused")}
	err := serviceWithDatabase(store, apps, teardown, database, &fakeForgetter{}).Remove(context.Background(), testProject, testApp, "pv1")
	if err == nil {
		t.Fatal("a removal that left a login reported success")
	}
	if len(store.deleted) != 0 {
		t.Fatalf("the row went while its login stayed: %v", store.deleted)
	}
	if fmt.Sprint(teardown.deleted) != "[pv-pv1]" {
		t.Fatalf("the preview kept running with a login it could not lose: %v", teardown.deleted)
	}
}

// A database that is not running cannot drop the login, so the row stays for the sweep to retry: the login of a
// removed preview must never outlive the row that remembers it.
func TestRemoval_ADatabaseThatIsDownKeepsTheRowButStillStopsThePreview(t *testing.T) {
	store := &fakeStore{held: readyPreview()}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", PreviewOf: testApp}}}
	teardown := &fakeTeardown{}
	database := &fakeDatabase{revokeErr: ErrDatabaseUnreachable}
	err := serviceWithDatabase(store, apps, teardown, database, &fakeForgetter{}).Remove(context.Background(), testProject, testApp, "pv1")
	if !errors.Is(err, ErrDatabaseUnreachable) {
		t.Fatalf("err = %v: a login left behind was reported as gone", err)
	}
	if len(store.deleted) != 0 {
		t.Fatalf("the row went while its login stayed: %v", store.deleted)
	}
	if fmt.Sprint(teardown.deleted) != "[pv-pv1]" {
		t.Fatalf("the preview kept running: %v", teardown.deleted)
	}
}

// The app goes first, so no deploy can make the login again after it is dropped; the drop is tried even when the app stays.
func TestRemoval_TheLoginIsDroppedAfterTheAppIsDeleted(t *testing.T) {
	store := &fakeStore{held: readyPreview()}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", PreviewOf: testApp}}}
	order := []string{}
	database := &fakeDatabase{onRevoke: func() { order = append(order, "revoke") }}
	teardown := &fakeTeardown{onDelete: func() { order = append(order, "app") }}
	if err := serviceWithDatabase(store, apps, teardown, database, &fakeForgetter{}).Remove(context.Background(), testProject, testApp, "pv1"); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(order) != "[app revoke]" {
		t.Fatalf("order %v", order)
	}
}

func TestWithdrawDatabaseAccess_TakesTheLoginFromEveryPreviewOfTheApp(t *testing.T) {
	first, second := &Preview{ID: "a", ProjectID: testProject, Status: StatusReady}, &Preview{ID: "b", ProjectID: testProject, Status: StatusBuilding}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{
		"pv-a": {ID: "pv-a", PreviewOf: testApp, PreviewDatabase: true},
		"pv-b": {ID: "pv-b", PreviewOf: testApp, PreviewDatabase: true},
	}}
	database, forget := &fakeDatabase{}, &fakeForgetter{}
	service := serviceWithDatabase(&fakeStore{listed: []*Preview{first, second}}, apps, &fakeTeardown{}, database, forget)
	if err := service.WithdrawDatabaseAccess(context.Background(), testProject, testApp); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(forget.forgotten) != "[pv-a pv-b]" {
		t.Fatalf("forgotten %v", forget.forgotten)
	}
}

// A preview whose hidden app is not there yet still may hold a login: the Grant ran before the app record changed.
func TestWithdrawDatabaseAccess_DropsTheLoginOfAPreviewWhoseAppIsGone(t *testing.T) {
	database := &fakeDatabase{}
	service := serviceWithDatabase(&fakeStore{listed: []*Preview{{ID: "a", ProjectID: testProject, Status: StatusReady}}}, &fakeApps{name: "web"}, &fakeTeardown{}, database, &fakeForgetter{})
	if err := service.WithdrawDatabaseAccess(context.Background(), testProject, testApp); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(database.revoked) != "[a]" {
		t.Fatalf("revoked %v", database.revoked)
	}
}

func TestWithdrawDatabaseAccess_AFailureIsToldAndTheRestAreStillTried(t *testing.T) {
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{
		"pv-a": {ID: "pv-a", PreviewOf: testApp, PreviewDatabase: true},
		"pv-b": {ID: "pv-b", PreviewOf: testApp, PreviewDatabase: true},
	}}
	forget := &fakeForgetter{err: errors.New("boom")}
	service := serviceWithDatabase(&fakeStore{listed: []*Preview{{ID: "a", ProjectID: testProject}, {ID: "b", ProjectID: testProject}}}, apps, &fakeTeardown{}, &fakeDatabase{}, forget)
	if err := service.WithdrawDatabaseAccess(context.Background(), testProject, testApp); err == nil || len(forget.forgotten) != 2 {
		t.Fatalf("err = %v, forgotten %v", err, forget.forgotten)
	}
}

func TestWithdrawDatabaseAccess_WithNoDatabaseWiredIsNothingToDo(t *testing.T) {
	service := NewService(&fakeStore{listed: []*Preview{{ID: "a"}}}, &fakeApps{name: "web"}, &fakeTeardown{}, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50})
	if err := service.WithdrawDatabaseAccess(context.Background(), testProject, testApp); err != nil {
		t.Fatal(err)
	}
}
