package apppreviews

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/trust"
)

const (
	testProject = "proj-abc"
	testApp     = "app-1"
	testDomain  = "apps.example.test"
)

type fakeStore struct {
	failed      map[string]string
	removing    []string
	deleted     []string
	held        *Preview
	opened      *Preview
	maxProject  int
	maxInstall  int
	openErr     error
	openedCount int
}

func (f *fakeStore) Open(_ context.Context, preview *Preview, maxPerProject, maxInstall int) (*Preview, error) {
	f.openedCount++
	f.opened, f.maxProject, f.maxInstall = preview, maxPerProject, maxInstall
	if f.held != nil && f.openErr == nil {
		return f.held, nil
	}
	return preview, f.openErr
}
func (f *fakeStore) Get(context.Context, string, string, string) (*Preview, error) {
	return f.held, nil
}
func (f *fakeStore) List(context.Context, string, string) ([]*Preview, error) { return nil, nil }
func (f *fakeStore) Count(context.Context, string) (int, error)               { return 0, nil }
func (f *fakeStore) MarkRemoving(_ context.Context, _, id string) error {
	f.removing = append(f.removing, id)
	return nil
}
func (f *fakeStore) Delete(_ context.Context, _, id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}
func (f *fakeStore) Fail(_ context.Context, _, id, reason string) error {
	if f.failed == nil {
		f.failed = map[string]string{}
	}
	f.failed[id] = reason
	return nil
}

type fakeApps struct {
	name      string
	siblings  map[string]*apphost.App
	createErr error
}

func (f *fakeApps) Get(projectID, id string) (*apphost.App, error) {
	if projectID != testProject {
		return nil, nil
	}
	if id == testApp {
		return &apphost.App{ID: id, ProjectID: projectID, Name: f.name, Image: "registry.test/acme/web:1", Port: 8080, Replicas: 2, Tier: domain.Standard,
			Status: apphost.StatusRunning}, nil
	}
	return f.siblings[id], nil
}

func (f *fakeApps) CreatePreview(app *apphost.App) error {
	if f.createErr != nil {
		return f.createErr
	}
	if f.siblings == nil {
		f.siblings = map[string]*apphost.App{}
	}
	f.siblings[app.ID] = app
	return nil
}

type fakeTeardown struct {
	deleted []string
	err     error
}

func (f *fakeTeardown) DeleteApp(_ context.Context, _, appID string, _ bool) error {
	f.deleted = append(f.deleted, appID)
	return f.err
}

type fakeLimits struct{ perProject int }

func (f fakeLimits) MaxAppPreviews(context.Context, string) (int, error) { return f.perProject, nil }

func newService(store *fakeStore, appName string, perProject int) *Service {
	return newServiceWith(store, &fakeApps{name: appName}, &fakeTeardown{}, perProject, nil)
}

func newServiceWith(store *fakeStore, apps *fakeApps, teardown *fakeTeardown, perProject int, gate *trust.Gate) *Service {
	return NewService(store, apps, teardown, fakeLimits{perProject: perProject},
		Options{Domain: testDomain, MaxInstall: 50, Gate: gate, Now: func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }})
}

type stubTrust struct{ state trust.State }

func (s stubTrust) ForProject(context.Context, string) (trust.State, error) { return s.state, nil }

func openRequest() Request {
	return Request{ProjectID: testProject, AppID: testApp, Number: 5, CommitSHA: "abc", Actor: "u1"}
}

func TestOpen_RefusesAForkBeforeTouchingTheStore(t *testing.T) {
	store := &fakeStore{}
	_, err := newService(store, "web", 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 7, CommitSHA: "abc", FromFork: true})
	if !errors.Is(err, ErrForkPreview) || store.openedCount != 0 {
		t.Fatalf("err = %v, store opened %d", err, store.openedCount)
	}
}

func TestOpen_ValidatesTheRequest(t *testing.T) {
	cases := map[string]Request{
		"no pull request number":     {ProjectID: testProject, AppID: testApp, Number: 0},
		"a negative number":          {ProjectID: testProject, AppID: testApp, Number: -3},
		"a commit that is no commit": {ProjectID: testProject, AppID: testApp, Number: 1, CommitSHA: strings.Repeat("a", 300)},
	}
	for name, request := range cases {
		var input *InputError
		if _, err := newService(&fakeStore{}, "web", 1).Open(context.Background(), request); !errors.As(err, &input) {
			t.Errorf("%s: err = %v, want an InputError", name, err)
		}
	}
}

func TestOpen_AnAppTheProjectDoesNotHoldIsNotFound(t *testing.T) {
	_, err := newService(&fakeStore{}, "web", 1).Open(context.Background(), Request{ProjectID: "proj-other", AppID: testApp, Number: 1})
	if !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpen_PassesThePlanCapAndTheInstallCapToTheStore(t *testing.T) {
	store := &fakeStore{}
	preview, err := newService(store, "web", 3).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 12, CommitSHA: "abc123", Actor: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if store.maxProject != 3 || store.maxInstall != 50 {
		t.Errorf("caps = %d and %d, want 3 and 50", store.maxProject, store.maxInstall)
	}
	if preview.Number != 12 || preview.Status != StatusBuilding || preview.CommitSHA != "abc123" || preview.CreatedBy != "u1" || preview.AppID != testApp {
		t.Errorf("preview %+v", preview)
	}
}

func TestOpen_APlanThatOffersNoPreviewsRefuses(t *testing.T) {
	store := &fakeStore{}
	_, err := newService(store, "web", 0).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1})
	if !errors.Is(err, ErrLimitReached) || store.openedCount != 0 {
		t.Fatalf("err = %v, store opened %d", err, store.openedCount)
	}
}

// The link cannot be guessed and carries no more of the app's name than a label allows.
func TestOpen_HostnameIsUnguessableAndAValidLabel(t *testing.T) {
	long := strings.Repeat("a", 40)
	first, err := newService(&fakeStore{}, long, 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	second, _ := newService(&fakeStore{}, long, 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1})
	label, domain, _ := strings.Cut(first.Hostname, ".")
	prefix, random, found := strings.Cut(label, "--")
	if !found || domain != testDomain || len(prefix) > 30 || len(random) != 26 || len(label) > 63 {
		t.Fatalf("hostname %q", first.Hostname)
	}
	if first.Hostname == second.Hostname {
		t.Error("two previews share a hostname")
	}
}

func TestOpen_PassesTheStoresRefusalOn(t *testing.T) {
	for _, refusal := range []error{ErrLimitReached, ErrInstallFull, ErrRemoving} {
		_, err := newService(&fakeStore{openErr: refusal}, "web", 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1})
		if !errors.Is(err, refusal) {
			t.Errorf("err = %v, want %v", err, refusal)
		}
	}
}

// The preview runs in a hidden sibling app: small, with none of the parent's secrets or database.
func TestOpen_MakesTheHiddenSiblingApp(t *testing.T) {
	apps := &fakeApps{name: "web"}
	preview, err := newServiceWith(&fakeStore{}, apps, &fakeTeardown{}, 3, nil).Open(context.Background(), openRequest())
	if err != nil {
		t.Fatal(err)
	}
	sibling := apps.siblings[preview.PreviewAppID()]
	if sibling == nil || sibling.PreviewOf != testApp || sibling.Tier != domain.Free || sibling.Replicas != 1 {
		t.Fatalf("sibling = %+v", sibling)
	}
}

// Pushing to the same pull request keeps the one sibling.
func TestOpen_AnExistingSiblingIsKept(t *testing.T) {
	apps := &fakeApps{name: "web"}
	store := &fakeStore{}
	service := newServiceWith(store, apps, &fakeTeardown{}, 3, nil)
	first, err := service.Open(context.Background(), openRequest())
	if err != nil {
		t.Fatal(err)
	}
	store.held = first
	apps.createErr = errors.New("would be a second create")
	if _, err := service.Open(context.Background(), openRequest()); err != nil {
		t.Fatalf("second open: %v", err)
	}
}

// No room in the plan is a visible FAILED preview that says so, never a silent drop.
func TestOpen_NoRoomInThePlanIsAVisibleFailedPreview(t *testing.T) {
	store := &fakeStore{}
	apps := &fakeApps{name: "web", createErr: &planbudget.Refusal{Dimension: "CPU"}}
	preview, err := newServiceWith(store, apps, &fakeTeardown{}, 3, nil).Open(context.Background(), openRequest())
	if err != nil {
		t.Fatalf("a refusal is the preview's state, not an error: %v", err)
	}
	if preview.Status != StatusFailed || preview.FailureReason != FailureNoRoom || store.failed[preview.ID] != FailureNoRoom {
		t.Fatalf("preview %+v, recorded %v", preview, store.failed)
	}
	if strings.Contains(preview.FailureReason, "CPU") {
		t.Errorf("the reason leaks the budget: %q", preview.FailureReason)
	}
}

func TestOpen_AnotherSiblingFailureIsAnError(t *testing.T) {
	boom := errors.New("database is down")
	apps := &fakeApps{name: "web", createErr: boom}
	if _, err := newServiceWith(&fakeStore{}, apps, &fakeTeardown{}, 3, nil).Open(context.Background(), openRequest()); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpen_ALimitedAccountGetsNoPreview(t *testing.T) {
	store := &fakeStore{}
	apps := &fakeApps{name: "web"}
	gate := trust.NewGate(stubTrust{state: trust.Limited}, trust.Policy{MinAgeDays: 90})
	_, err := newServiceWith(store, apps, &fakeTeardown{}, 3, gate).Open(context.Background(), openRequest())
	if !errors.Is(err, trust.ErrVerificationRequired) || store.openedCount != 0 || len(apps.siblings) != 0 {
		t.Fatalf("err = %v, opened %d, siblings %d", err, store.openedCount, len(apps.siblings))
	}
}

func TestOpen_AParentWithNoPageIsRefusedBeforeAnythingIsStored(t *testing.T) {
	store := &fakeStore{}
	apps := &fakeApps{name: "web"}
	service := newServiceWith(store, apps, &fakeTeardown{}, 3, nil)
	service.apps = internalParent{apps}
	var input *InputError
	if _, err := service.Open(context.Background(), openRequest()); !errors.As(err, &input) || store.openedCount != 0 {
		t.Fatalf("err = %v, opened %d", err, store.openedCount)
	}
}

type internalParent struct{ *fakeApps }

func (p internalParent) Get(projectID, id string) (*apphost.App, error) {
	app, err := p.fakeApps.Get(projectID, id)
	if app != nil && id == testApp {
		app.Internal, app.Port = true, 0
	}
	return app, err
}

func TestRemove_TakesTheSiblingThenTheRow(t *testing.T) {
	store := &fakeStore{held: &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject}}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject}}}
	teardown := &fakeTeardown{}
	if err := newServiceWith(store, apps, teardown, 3, nil).Remove(context.Background(), testProject, testApp, "pv1"); err != nil {
		t.Fatal(err)
	}
	if len(teardown.deleted) != 1 || teardown.deleted[0] != "pv-pv1" || len(store.removing) != 1 || len(store.deleted) != 1 {
		t.Fatalf("teardown %v removing %v deleted %v", teardown.deleted, store.removing, store.deleted)
	}
}

// A teardown that fails leaves the row REMOVING for the sweep to retry; it never drops a row whose container may be alive.
func TestRemove_AFailedTeardownKeepsTheRowRemoving(t *testing.T) {
	store := &fakeStore{held: &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject}}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject}}}
	teardown := &fakeTeardown{err: errors.New("cluster unreachable")}
	if err := newServiceWith(store, apps, teardown, 3, nil).Remove(context.Background(), testProject, testApp, "pv1"); err == nil {
		t.Fatal("a failed teardown reported success")
	}
	if len(store.removing) != 1 || len(store.deleted) != 0 {
		t.Fatalf("removing %v deleted %v", store.removing, store.deleted)
	}
}

func TestRemove_APreviewThatNeverGotItsSiblingJustGoes(t *testing.T) {
	store := &fakeStore{held: &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject}}
	teardown := &fakeTeardown{}
	if err := newServiceWith(store, &fakeApps{name: "web"}, teardown, 3, nil).Remove(context.Background(), testProject, testApp, "pv1"); err != nil {
		t.Fatal(err)
	}
	if len(teardown.deleted) != 0 || len(store.deleted) != 1 {
		t.Fatalf("teardown %v deleted %v", teardown.deleted, store.deleted)
	}
}

func TestRemove_UnknownPreviewIsNotFound(t *testing.T) {
	if err := newService(&fakeStore{}, "web", 3).Remove(context.Background(), testProject, testApp, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}
