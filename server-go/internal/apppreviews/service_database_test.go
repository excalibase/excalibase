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

// A database that is not running cannot drop the login: the preview and its app go, the row stays for the sweep to
// finish, and the removal is not a failure, so deleting a project whose database is stopped still succeeds.
func TestRemoval_ADatabaseThatIsDownLeavesTheLoginToTheSweepAndTheRemovalSucceeds(t *testing.T) {
	store := &fakeStore{held: readyPreview()}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", PreviewOf: testApp}}}
	teardown := &fakeTeardown{}
	database := &fakeDatabase{revokeErr: ErrDatabaseUnreachable}
	if err := serviceWithDatabase(store, apps, teardown, database, &fakeForgetter{}).Remove(context.Background(), testProject, testApp, "pv1"); err != nil {
		t.Fatalf("a removal blocked by a stopped database failed: %v", err)
	}
	if len(store.deleted) != 0 {
		t.Fatalf("the row went while its login stayed: %v", store.deleted)
	}
	if fmt.Sprint(teardown.deleted) != "[pv-pv1]" {
		t.Fatalf("the preview kept running: %v", teardown.deleted)
	}
}

func TestRemoveAllInProject_WithTheDatabaseStoppedStillSucceedsForEveryPreview(t *testing.T) {
	first, second := &Preview{ID: "a", AppID: testApp, ProjectID: testProject}, &Preview{ID: "b", AppID: testApp, ProjectID: testProject}
	store := &fakeStore{inProject: []*Preview{first, second}, getByID: map[string]*Preview{"a": first, "b": second}}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{
		"pv-a": {ID: "pv-a", PreviewOf: testApp}, "pv-b": {ID: "pv-b", PreviewOf: testApp}}}
	teardown := &fakeTeardown{}
	service := serviceWithDatabase(store, apps, teardown, &fakeDatabase{revokeErr: ErrDatabaseUnreachable}, &fakeForgetter{})
	if err := service.RemoveAllInProject(context.Background(), testProject); err != nil {
		t.Fatalf("deleting the project failed on its stopped database: %v", err)
	}
	if len(teardown.deleted) != 2 {
		t.Fatalf("apps deleted %v", teardown.deleted)
	}
}

// An app delete keeps the database, so a login that cannot be dropped now has no later chance if its row goes with the
// app: the delete is refused, the row stays, and the login is dropped once the database runs.
func TestRemoveAllOf_WithTheDatabaseStoppedRefusesTheDeleteAndKeepsTheRow(t *testing.T) {
	held := readyPreview()
	store := &fakeStore{held: held, listed: []*Preview{held}}
	database := &fakeDatabase{revokeErr: ErrDatabaseUnreachable}
	service := serviceWithDatabase(store, &fakeApps{name: "web"}, &fakeTeardown{}, database, &fakeForgetter{})
	if err := service.RemoveAllOf(context.Background(), testProject, testApp); !errors.Is(err, errLoginPending) {
		t.Fatalf("an app delete with a login still to drop went on: %v", err)
	}
	if len(store.deleted) != 0 {
		t.Fatalf("the row that remembers the login was deleted: %v", store.deleted)
	}
	database.revokeErr = nil
	if err := service.RemoveAllOf(context.Background(), testProject, testApp); err != nil {
		t.Fatalf("the delete after the database ran: %v", err)
	}
	if len(store.deleted) != 1 || fmt.Sprint(database.revoked) != "[pv1 pv1]" {
		t.Fatalf("deleted %v, revoked %v", store.deleted, database.revoked)
	}
}

// A disconnect keeps the app and so its previews' rows: a login that a stopped database cannot drop waits in the
// REMOVING row for the sweep, and the disconnect itself goes through.
func TestRemoveAllOnDisconnect_WithTheDatabaseStoppedWorksAndKeepsTheRowForTheSweep(t *testing.T) {
	held := readyPreview()
	store := &fakeStore{held: held, listed: []*Preview{held}}
	database := &fakeDatabase{revokeErr: ErrDatabaseUnreachable}
	service := serviceWithDatabase(store, &fakeApps{name: "web"}, &fakeTeardown{}, database, &fakeForgetter{})
	if err := service.RemoveAllOnDisconnect(context.Background(), testProject, testApp); err != nil {
		t.Fatalf("a disconnect was refused for a login the sweep will drop: %v", err)
	}
	if len(store.deleted) != 0 {
		t.Fatalf("the row that remembers the login was deleted: %v", store.deleted)
	}
	if len(store.removing) != 1 || store.removing[0] != held.ID {
		t.Fatalf("the preview was not left REMOVING for the sweep: %v", store.removing)
	}
}

// The sweep takes a removal that waits on a stopped database again and again, without counting it a failure, and
// finishes it when the database runs.
func TestSweep_ALoginWaitingOnAStoppedDatabaseIsNotAFailureAndIsDroppedWhenItRuns(t *testing.T) {
	store := &fakeStore{due: []*Preview{{ID: "pv1", AppID: testApp, ProjectID: testProject}}}
	database := &fakeDatabase{revokeErr: ErrDatabaseUnreachable}
	service := NewService(store, &fakeApps{siblings: siblingOf("pv1")}, &fakeTeardown{}, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Database: database, Forget: &fakeForgetter{}})
	if report := service.Sweep(context.Background()); report.Failed != 0 || report.Removed != 0 || len(store.deleted) != 0 {
		t.Fatalf("report %+v, deleted %v", report, store.deleted)
	}
	database.revokeErr = nil
	if report := service.Sweep(context.Background()); report.Removed != 1 || len(store.deleted) != 1 {
		t.Fatalf("report %+v, deleted %v", report, store.deleted)
	}
}

// A login that waited on a stopped database is locked by the first pass after the database runs, not after the grace.
func TestSweep_ALoginOfAPreviewBeingRemovedIsDroppedAtOnceNotAfterTheGrace(t *testing.T) {
	live := &Preview{ID: "live", AppID: testApp, ProjectID: testProject, Status: StatusReady}
	gone := &Preview{ID: "gone", AppID: testApp, ProjectID: testProject, Status: StatusRemoving}
	store := &fakeStore{projects: []string{testProject}, inProject: []*Preview{live, gone}}
	database := &fakeDatabase{}
	service := NewService(store, &fakeApps{}, &fakeTeardown{}, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Database: database})
	if report := service.Sweep(context.Background()); report.Failed != 0 {
		t.Fatalf("report %+v", report)
	}
	if fmt.Sprint(database.revoked) != "[gone]" {
		t.Fatalf("revoked %v, want only the preview being removed", database.revoked)
	}
	database.revokeErr = ErrDatabaseUnreachable
	if report := service.Sweep(context.Background()); report.Failed != 0 {
		t.Fatalf("a stopped database counted a failure: %+v", report)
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

// The network goes whether or not the database answers: a stopped database must not leave the preview's reach open.
func TestWithdrawDatabaseAccess_ADatabaseThatIsDownStillTakesTheNetworkAndTellsTheLoginRemains(t *testing.T) {
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-a": {ID: "pv-a", PreviewOf: testApp, PreviewDatabase: true}}}
	forget := &fakeForgetter{err: ErrDatabaseUnreachable}
	service := serviceWithDatabase(&fakeStore{listed: []*Preview{{ID: "a", ProjectID: testProject}}}, apps, &fakeTeardown{}, &fakeDatabase{revokeErr: ErrDatabaseUnreachable}, forget)
	if err := service.WithdrawDatabaseAccess(context.Background(), testProject, testApp); !errors.Is(err, ErrDatabaseUnreachable) {
		t.Fatalf("err = %v", err)
	}
	if fmt.Sprint(forget.forgotten) != "[pv-a]" {
		t.Fatalf("the preview was not taken off the network: %v", forget.forgotten)
	}
}

// The setting went off while the database was down: the sweep finishes the withdrawal of every preview that still has a login.
func TestSweep_TakesTheLoginFromPreviewsWhoseAppSettingIsOff(t *testing.T) {
	on, off := &Preview{ID: "a", AppID: "app-on", ProjectID: testProject, Status: StatusReady}, &Preview{ID: "b", AppID: "app-off", ProjectID: testProject, Status: StatusReady}
	removing := &Preview{ID: "c", AppID: "app-off", ProjectID: testProject, Status: StatusRemoving}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{
		"pv-a": {ID: "pv-a", PreviewOf: "app-on", PreviewDatabase: true},
		"pv-b": {ID: "pv-b", PreviewOf: "app-off", PreviewDatabase: true},
		"pv-c": {ID: "pv-c", PreviewOf: "app-off", PreviewDatabase: true},
	}}
	store := &fakeStore{projects: []string{testProject}, inProject: []*Preview{on, off, removing}}
	forget := &fakeForgetter{}
	settings := settingByApp{"app-on": true}
	service := NewService(store, apps, &fakeTeardown{}, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Database: &fakeDatabase{}, Forget: forget, Setting: settings})
	if report := service.Sweep(context.Background()); report.Failed != 0 {
		t.Fatalf("report %+v", report)
	}
	if fmt.Sprint(forget.forgotten) != "[pv-b]" {
		t.Fatalf("forgotten %v, want only the ready preview whose app turned it off", forget.forgotten)
	}
}

func TestSweep_AnUnreadableSettingLeavesTheLoginAloneAndCountsAFailure(t *testing.T) {
	off := &Preview{ID: "b", AppID: "app-off", ProjectID: testProject, Status: StatusReady}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-b": {ID: "pv-b", PreviewOf: "app-off", PreviewDatabase: true}}}
	forget := &fakeForgetter{}
	service := NewService(&fakeStore{projects: []string{testProject}, inProject: []*Preview{off}}, apps, &fakeTeardown{}, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Database: &fakeDatabase{}, Forget: forget, Setting: &fakeDatabase{settingErr: errors.New("db down")}})
	if report := service.Sweep(context.Background()); report.Failed != 1 || len(forget.forgotten) != 0 {
		t.Fatalf("report %+v, forgotten %v", report, forget.forgotten)
	}
}

type settingByApp map[string]bool

func (s settingByApp) PreviewDatabaseRead(_ context.Context, _, appID string) (bool, error) {
	return s[appID], nil
}
