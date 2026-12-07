package apppreviews

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/trust"
)

const (
	testSHA     = "1111111111111111111111111111111111111111"
	testProject = "proj-abc"
	testApp     = "app-1"
	testDomain  = "apps.example.test"
)

type fakeStore struct {
	// getFn, when set, answers every Get.
	getFn       func() *Preview
	failed      map[string]string
	removing    []string
	deleted     []string
	held        *Preview
	opened      *Preview
	maxProject  int
	maxInstall  int
	openErr     error
	openedCount int
	listed      []*Preview
	counted     int
	// claimRefused answers a user removal's claim; released records the claims given back.
	claimRefused error
	released     []string
	expired      []string
	// getSeq answers the next Gets in order, then the other fields answer.
	getSeq        []*Preview
	listErr       error
	removalClaims []string
	releaseErr    error
	ready         map[string]string
	// due is what the sweep finds; claimErr answers a claim per preview id.
	due       []*Preview
	claimErr  map[string]error
	claimed   []string
	idleFor   time.Duration
	stuckFor  time.Duration
	deleteErr error
	inProject []*Preview
	// projects are those holding previews.
	projects []string
	// getByID, when set, answers Get by preview id.
	getByID map[string]*Preview
}

// fakeMu guards the fakes' records: removals of a project run in parallel.
var fakeMu sync.Mutex

func (f *fakeStore) Due(_ context.Context, idleFor, stuckFor time.Duration, _ int) ([]*Preview, error) {
	f.idleFor, f.stuckFor = idleFor, stuckFor
	return f.due, nil
}
func (f *fakeStore) Claim(_ context.Context, _, id string, _, _ time.Duration) error {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	if err := f.claimErr[id]; err != nil {
		return err
	}
	f.claimed = append(f.claimed, id)
	return nil
}
func (f *fakeStore) Projects(context.Context) ([]string, error)              { return f.projects, nil }
func (f *fakeStore) ListProject(context.Context, string) ([]*Preview, error) { return f.inProject, nil }

func (f *fakeStore) Open(_ context.Context, preview *Preview, maxPerProject, maxInstall int) (*Preview, error) {
	f.openedCount++
	f.opened, f.maxProject, f.maxInstall = preview, maxPerProject, maxInstall
	if f.held != nil && f.openErr == nil {
		return f.held, nil
	}
	return preview, f.openErr
}
func (f *fakeStore) Get(_ context.Context, _, appID, id string) (*Preview, error) {
	if len(f.getSeq) > 0 {
		next := f.getSeq[0]
		f.getSeq = f.getSeq[1:]
		return next, nil
	}
	if f.getByID != nil {
		if held := f.getByID[id]; held != nil && held.AppID == appID {
			return held, nil
		}
		return nil, nil
	}
	if f.getFn != nil {
		return f.getFn(), nil
	}
	if f.held == nil && f.opened != nil {
		return f.opened, nil
	}
	return f.held, nil
}
func (f *fakeStore) List(context.Context, string, string) ([]*Preview, error) {
	return f.listed, f.listErr
}
func (f *fakeStore) Count(context.Context, string) (int, error) { return f.counted, nil }
func (f *fakeStore) MarkRemoving(_ context.Context, _, id string) error {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	f.removing = append(f.removing, id)
	return nil
}
func (f *fakeStore) ClaimRemoval(_ context.Context, _, id string, _ time.Duration) (*RemovalClaim, error) {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	if f.claimRefused != nil {
		return nil, f.claimRefused
	}
	f.removalClaims = append(f.removalClaims, id)
	return &RemovalClaim{PreviousStatus: StatusReady}, nil
}

func (f *fakeStore) ReleaseRemoval(_ context.Context, _, id string, _ *RemovalClaim) error {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	f.released = append(f.released, id)
	return f.releaseErr
}

func (f *fakeStore) ExpireRemoval(ctx context.Context, _, id string, _ *RemovalClaim, _ time.Duration) error {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	f.expired = append(f.expired, id)
	return nil
}

func (f *fakeStore) Delete(_ context.Context, _, id string) error {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	f.deleted = append(f.deleted, id)
	return f.deleteErr
}
func (f *fakeStore) FindByNumber(_ context.Context, _, _ string, number int) (*Preview, error) {
	if f.held != nil && f.held.Number == number {
		return f.held, nil
	}
	return nil, nil
}
func (f *fakeStore) MarkReady(_ context.Context, _, id, deployedSHA string) error {
	if f.ready == nil {
		f.ready = map[string]string{}
	}
	f.ready[id] = deployedSHA
	return nil
}
func (f *fakeStore) FailBuilding(ctx context.Context, project, id, _, reason string) error {
	return f.Fail(ctx, project, id, reason)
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
	// createFunc, when set, answers each create.
	createFunc func(*apphost.App) error
	// parentStatus is the parent's status; empty is running.
	parentStatus string
}

func (f *fakeApps) Get(projectID, id string) (*apphost.App, error) {
	if projectID != testProject {
		return nil, nil
	}
	if id == testApp {
		return &apphost.App{ID: id, ProjectID: projectID, Name: f.name, Image: "registry.test/acme/web:1", Port: 8080, Replicas: 2, Tier: domain.Standard,
			Status: cmpOr(f.parentStatus, apphost.StatusRunning)}, nil
	}
	return f.siblings[id], nil
}

func (f *fakeApps) CreatePreview(app *apphost.App) error {
	if f.createFunc != nil {
		return f.createFunc(app)
	}
	if f.createErr != nil {
		return f.createErr
	}

	if f.siblings == nil {
		f.siblings = map[string]*apphost.App{}
	}
	f.siblings[app.ID] = app
	return nil
}

func cmpOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

type fakeTeardown struct {
	deleted []string
	err     error
	// errFor answers a delete of one app id.
	errFor map[string]error
	// unwired is a delete that would not remove an app's previews first.
	unwired bool
	// onDelete runs inside a delete, before it answers.
	onDelete func()
}

func (f *fakeTeardown) PreviewRemoverWired() bool { return !f.unwired }

func (f *fakeTeardown) DeleteApp(_ context.Context, _, appID string, _ bool) error {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	f.deleted = append(f.deleted, appID)
	if f.onDelete != nil {
		f.onDelete()
	}
	if err := f.errFor[appID]; err != nil {
		return err
	}
	return f.err
}

type fakeLimits struct{ perProject int }

func (f fakeLimits) MaxAppPreviews(context.Context, string) (int, error) { return f.perProject, nil }

func newService(store *fakeStore, appName string, perProject int) *Service {
	return newServiceWith(store, &fakeApps{name: appName}, &fakeTeardown{}, perProject, nil)
}

func newServiceWith(store *fakeStore, apps *fakeApps, teardown *fakeTeardown, perProject int, gate *trust.Gate) *Service {
	return NewService(store, apps, teardown, fakeLimits{perProject: perProject},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Gate: gate, Now: func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }})
}

type stubTrust struct{ state trust.State }

func (s stubTrust) ForProject(context.Context, string) (trust.State, error) { return s.state, nil }

func openRequest() Request {
	return Request{ProjectID: testProject, AppID: testApp, Number: 5, CommitSHA: testSHA, Actor: "u1"}
}

func TestOpen_RefusesAForkBeforeTouchingTheStore(t *testing.T) {
	store := &fakeStore{}
	_, err := newService(store, "web", 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 7, CommitSHA: testSHA, FromFork: true})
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
	_, err := newService(&fakeStore{}, "web", 1).Open(context.Background(), Request{ProjectID: "proj-other", AppID: testApp, Number: 1, CommitSHA: testSHA})
	if !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpen_PassesThePlanCapAndTheInstallCapToTheStore(t *testing.T) {
	store := &fakeStore{}
	preview, err := newService(store, "web", 3).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 12, CommitSHA: testSHA, Actor: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if store.maxProject != 3 || store.maxInstall != 50 {
		t.Errorf("caps = %d and %d, want 3 and 50", store.maxProject, store.maxInstall)
	}
	if preview.Number != 12 || preview.Status != StatusBuilding || preview.CommitSHA != testSHA || preview.CreatedBy != "u1" || preview.AppID != testApp {
		t.Errorf("preview %+v", preview)
	}
}

func TestOpen_APlanThatOffersNoPreviewsRefuses(t *testing.T) {
	store := &fakeStore{}
	_, err := newService(store, "web", 0).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1, CommitSHA: testSHA})
	if !errors.Is(err, ErrLimitReached) || store.openedCount != 0 {
		t.Fatalf("err = %v, store opened %d", err, store.openedCount)
	}
}

// The link cannot be guessed: its first label is the preview app's own name, which carries 128 random bits.
func TestOpen_HostnameIsTheSiblingsUnguessableAddress(t *testing.T) {
	apps := &fakeApps{name: "web"}
	first, err := newServiceWith(&fakeStore{}, apps, &fakeTeardown{}, 1, nil).Open(context.Background(), openRequest())
	if err != nil {
		t.Fatal(err)
	}
	second, err := newServiceWith(&fakeStore{}, &fakeApps{name: "web"}, &fakeTeardown{}, 1, nil).Open(context.Background(), openRequest())
	if err != nil {
		t.Fatal(err)
	}
	sibling := apps.siblings[first.PreviewAppID()]
	want, err := apphost.Route{Domain: testDomain}.Hostname(sibling.Name, testProject)
	if err != nil || first.Hostname != want {
		t.Fatalf("hostname %q, want the route of %q = %q (%v)", first.Hostname, sibling.Name, want, err)
	}
	label, _, _ := strings.Cut(first.Hostname, ".")
	if len(label) > 63 || strings.Contains(label[2:4], "--") || len(sibling.Name) != 29 {
		t.Errorf("label %q, name %q", label, sibling.Name)
	}
	if first.Hostname == second.Hostname {
		t.Error("two previews share a hostname")
	}
}

func TestOpen_PassesTheStoresRefusalOn(t *testing.T) {
	for _, refusal := range []error{ErrLimitReached, ErrInstallFull, ErrRemoving} {
		_, err := newService(&fakeStore{openErr: refusal}, "web", 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1, CommitSHA: testSHA})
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
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: testApp}}}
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
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: testApp}}}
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

func TestOpen_ACommitMustBeAGitObjectName(t *testing.T) {
	for _, bad := range []string{"", "abc", "zzzz1111111111111111111111111111111111", strings.Repeat("a", 41)} {
		request := openRequest()
		request.CommitSHA = bad
		var input *InputError
		if _, err := newService(&fakeStore{}, "web", 3).Open(context.Background(), request); !errors.As(err, &input) {
			t.Errorf("commit %q: err = %v, want an InputError", bad, err)
		}
	}
}

func TestOpen_NoAppsDomainMeansNoPreview(t *testing.T) {
	store := &fakeStore{}
	service := NewService(store, &fakeApps{name: "web"}, &fakeTeardown{}, fakeLimits{perProject: 3}, Options{MaxInstall: 50})
	if _, err := service.Open(context.Background(), openRequest()); !errors.Is(err, apphost.ErrNoRoute) || store.openedCount != 0 {
		t.Fatalf("err = %v, opened %d", err, store.openedCount)
	}
}

// The sibling failing for any reason other than the plan's budget leaves a FAILED row, not a BUILDING one that holds a slot for nothing.
func TestOpen_AnotherSiblingFailureFailsTheRow(t *testing.T) {
	store := &fakeStore{}
	apps := &fakeApps{name: "web", createErr: errors.New("database is down")}
	preview, err := newServiceWith(store, apps, &fakeTeardown{}, 3, nil).Open(context.Background(), openRequest())
	if err == nil || preview != nil {
		t.Fatalf("preview %+v, err %v", preview, err)
	}
	if len(store.failed) != 1 {
		t.Fatalf("the row was not failed: %v", store.failed)
	}
}

// Two opens of one pull request race to make the sibling; the loser finds it made and carries on.
func TestOpen_ADuplicateSiblingIsTheOtherOpensWork(t *testing.T) {
	apps := &fakeApps{name: "web"}
	service := newServiceWith(&fakeStore{}, apps, &fakeTeardown{}, 3, nil)
	apps.createFunc = func(app *apphost.App) error {
		apps.siblings = map[string]*apphost.App{app.ID: app}
		return apphost.ErrAppNameTaken
	}
	if _, err := service.Open(context.Background(), openRequest()); err != nil {
		t.Fatalf("err = %v", err)
	}
}

// A removal that lands between the row's reopening and the app's making must not leave an app no row owns.
func TestOpen_ARemovalBeforeTheSiblingIsMadeLeavesNothingBehind(t *testing.T) {
	for name, after := range map[string]func() *Preview{
		"being removed": func() *Preview { return &Preview{Status: StatusRemoving} },
		"row gone":      func() *Preview { return nil },
	} {
		store := &fakeStore{getFn: after}
		teardown := &fakeTeardown{}
		_, err := newServiceWith(store, &fakeApps{name: "web"}, teardown, 3, nil).Open(context.Background(), openRequest())
		if !errors.Is(err, ErrRemoving) || len(teardown.deleted) != 1 {
			t.Errorf("%s: err = %v, teardown %v", name, err, teardown.deleted)
		}
	}
}

// A reopen that finds the app already made is held to the same re-read: a removal that began meanwhile wins.
func TestOpen_AnExistingSiblingOfAPreviewBeingRemovedIsTakenBack(t *testing.T) {
	apps := &fakeApps{name: "web"}
	service := newServiceWith(&fakeStore{}, apps, &fakeTeardown{}, 3, nil)
	first, err := service.Open(context.Background(), openRequest())
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeStore{held: first, getFn: func() *Preview { return &Preview{Status: StatusRemoving} }}
	teardown := &fakeTeardown{}
	_, err = newServiceWith(store, apps, teardown, 3, nil).Open(context.Background(), openRequest())
	if !errors.Is(err, ErrRemoving) || len(teardown.deleted) != 1 {
		t.Fatalf("err = %v, teardown %v", err, teardown.deleted)
	}
}

func TestRemoveAllOf_RemovesEveryPreviewOfTheApp(t *testing.T) {
	one := &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject, Number: 1}
	two := &Preview{ID: "pv2", AppID: testApp, ProjectID: testProject, Number: 2}
	store := &fakeStore{listed: []*Preview{one, two}, getFn: func() *Preview { return one }}
	teardown := &fakeTeardown{}
	if err := newServiceWith(store, &fakeApps{name: "web"}, teardown, 3, nil).RemoveAllOf(context.Background(), testProject, testApp); err != nil {
		t.Fatal(err)
	}
	if len(store.removing) != 2 || len(store.deleted) != 2 {
		t.Fatalf("removing %v deleted %v", store.removing, store.deleted)
	}
}

func TestRemoveAllOf_OnePreviewThatStaysStopsItWithTheError(t *testing.T) {
	one := &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject, Number: 7}
	store := &fakeStore{listed: []*Preview{one}, getFn: func() *Preview { return one }}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: testApp}}}
	err := newServiceWith(store, apps, &fakeTeardown{err: errors.New("pods remain")}, 3, nil).RemoveAllOf(context.Background(), testProject, testApp)
	if err == nil || !strings.Contains(err.Error(), "#7") || len(store.deleted) != 0 {
		t.Fatalf("err = %v, deleted %v", err, store.deleted)
	}
}

func TestLabelOf_AMalformedHostnameIsRefusedNotAPanic(t *testing.T) {
	if label := (&Preview{Hostname: "pv-short.apps.test"}).labelOf(); label != "" {
		t.Errorf("label = %q", label)
	}
}

// A webhook arriving while the parent is being deleted must not open a preview the delete would then strand.
func TestOpen_RefusesAParentThatIsBeingDeleted(t *testing.T) {
	store := &fakeStore{}
	apps := &fakeApps{name: "web", parentStatus: apphost.StatusDeleting}
	_, err := newServiceWith(store, apps, &fakeTeardown{}, 3, nil).Open(context.Background(), openRequest())
	var input *InputError
	if !errors.As(err, &input) || store.openedCount != 0 || len(apps.siblings) != 0 {
		t.Fatalf("err = %v, opened %d, siblings %v", err, store.openedCount, apps.siblings)
	}
}

// Previews that outlive their app's delete are a leak, so a service wired without the remover opens none.
func TestOpen_RefusesWhenAnAppsDeleteWouldLeaveItsPreviews(t *testing.T) {
	store := &fakeStore{}
	_, err := newServiceWith(store, &fakeApps{name: "web"}, &fakeTeardown{unwired: true}, 3, nil).Open(context.Background(), openRequest())
	if err == nil || store.openedCount != 0 {
		t.Fatalf("err = %v, opened %d", err, store.openedCount)
	}
}

// An app already gone is what a take-back or a removal wants, so it is done, not a failure.
func TestOpen_APreviewsAppAlreadyGoneIsTakenBackWithoutAnError(t *testing.T) {
	store := &fakeStore{getFn: func() *Preview { return &Preview{Status: StatusRemoving} }}
	teardown := &fakeTeardown{err: apphost.ErrAppNotFound}
	_, err := newServiceWith(store, &fakeApps{name: "web"}, teardown, 3, nil).Open(context.Background(), openRequest())
	if !errors.Is(err, ErrRemoving) {
		t.Fatalf("err = %v, want ErrRemoving", err)
	}
}

func TestRemove_AnAppAlreadyGoneStillDropsTheRow(t *testing.T) {
	store := &fakeStore{held: &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject}}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: testApp}}}
	teardown := &fakeTeardown{err: apphost.ErrAppNotFound}
	if err := newServiceWith(store, apps, teardown, 3, nil).Remove(context.Background(), testProject, testApp, "pv1"); err != nil {
		t.Fatal(err)
	}
	if len(store.deleted) != 1 {
		t.Fatalf("deleted %v", store.deleted)
	}
}

// A preview that went between the list and its removal is already what the delete wanted.
func TestRemoveAllOf_APreviewAlreadyGoneIsDone(t *testing.T) {
	gone := &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject, Number: 1}
	store := &fakeStore{listed: []*Preview{gone}, getFn: func() *Preview { return nil }}
	if err := newServiceWith(store, &fakeApps{name: "web"}, &fakeTeardown{}, 3, nil).RemoveAllOf(context.Background(), testProject, testApp); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestRemoveByNumber_FindsThePullRequestsPreviewAndRemovesIt(t *testing.T) {
	store := &fakeStore{held: &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject, Number: 9}}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: testApp}}}
	teardown := &fakeTeardown{}
	service := newServiceWith(store, apps, teardown, 3, nil)
	if err := service.RemoveByNumber(context.Background(), testProject, testApp, 9); err != nil {
		t.Fatal(err)
	}
	if len(teardown.deleted) != 1 || len(store.deleted) != 1 {
		t.Fatalf("teardown %v deleted %v", teardown.deleted, store.deleted)
	}
	// A pull request that never had a preview is nothing to remove.
	if err := service.RemoveByNumber(context.Background(), testProject, testApp, 10); err != nil {
		t.Fatalf("no preview for #10: %v", err)
	}
}

func TestReady_RecordsTheCommitServed(t *testing.T) {
	store := &fakeStore{held: &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject, Hostname: "pv--x-a.apps.test"}}
	preview, err := newService(store, "web", 3).Ready(context.Background(), testProject, testApp, "pv1", "abc123")
	if err != nil {
		t.Fatal(err)
	}
	if store.ready["pv1"] != "abc123" || preview.URL() != "https://pv--x-a.apps.test" {
		t.Fatalf("ready = %v, preview %+v", store.ready, preview)
	}
}

func TestFail_RecordsAReasonForAPreview(t *testing.T) {
	store := &fakeStore{}
	if err := newService(store, "web", 3).Fail(context.Background(), testProject, "pv1", "the build failed"); err != nil {
		t.Fatal(err)
	}
	if store.failed["pv1"] != "the build failed" {
		t.Fatalf("failed = %v", store.failed)
	}
}

// The parent began its delete between the read and the make: the pull request gets nothing, and the preview row is left to the delete's sweep.
func TestOpen_AParentThatIsGoneWhileTheSiblingIsMadeIsARemovedPreviewNotAFailure(t *testing.T) {
	store := &fakeStore{}
	apps := &fakeApps{name: "web", createErr: apphost.ErrPreviewParentGone}
	_, err := newServiceWith(store, apps, &fakeTeardown{}, 3, nil).Open(context.Background(), openRequest())
	if !errors.Is(err, ErrRemoving) {
		t.Fatalf("err = %v, want ErrRemoving", err)
	}
	if len(store.failed) != 0 {
		t.Errorf("the preview was marked failed: %v", store.failed)
	}
}

type fakeStanding struct {
	// answers is what each call says, in order; the last one repeats.
	answers []bool
	err     error
	calls   int
}

func (f *fakeStanding) Serving(context.Context, string) (bool, error) {
	f.calls++
	if f.err != nil {
		return false, f.err
	}
	if len(f.answers) == 0 {
		return true, nil
	}
	return f.answers[min(f.calls, len(f.answers))-1], nil
}

func serviceWithStanding(store *fakeStore, apps *fakeApps, teardown *fakeTeardown, standing Standing) *Service {
	return NewService(store, apps, teardown, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Standing: standing})
}

func TestOpen_AProjectThatIsNotServingGetsNoPreview(t *testing.T) {
	store := &fakeStore{}
	apps := &fakeApps{name: "web"}
	_, err := serviceWithStanding(store, apps, &fakeTeardown{}, &fakeStanding{answers: []bool{false}}).Open(context.Background(), openRequest())
	if !errors.Is(err, ErrProjectNotServing) || store.openedCount != 0 || len(apps.siblings) != 0 {
		t.Fatalf("err %v, store opened %d, siblings %v", err, store.openedCount, apps.siblings)
	}
}

func TestOpen_AStandingThatCannotBeReadRefuses(t *testing.T) {
	store := &fakeStore{}
	_, err := serviceWithStanding(store, &fakeApps{name: "web"}, &fakeTeardown{}, &fakeStanding{err: errors.New("db down")}).Open(context.Background(), openRequest())
	if err == nil || errors.Is(err, ErrProjectNotServing) || store.openedCount != 0 {
		t.Fatalf("err %v, store opened %d: an unreadable standing must refuse, and say why", err, store.openedCount)
	}
}

// The project went down between the first look and the row: the stop may have listed no row, so this open takes its own back.
func TestOpen_AProjectStoppedWhileTheRowWasMadeTakesTheRowBack(t *testing.T) {
	store := &fakeStore{}
	apps := &fakeApps{name: "web"}
	standing := &fakeStanding{answers: []bool{true, false}}
	_, err := serviceWithStanding(store, apps, &fakeTeardown{}, standing).Open(context.Background(), openRequest())
	if !errors.Is(err, ErrProjectNotServing) {
		t.Fatalf("err = %v", err)
	}
	if len(store.removing) != 1 || len(store.deleted) != 1 || len(apps.siblings) != 0 {
		t.Fatalf("removing %v deleted %v siblings %v: the row must not outlive the refusal", store.removing, store.deleted, apps.siblings)
	}
}

func serviceWithLifetime(store *fakeStore, lifetime time.Duration) *Service {
	return NewService(store, &fakeApps{name: "web"}, &fakeTeardown{}, fakeLimits{perProject: 3},
		Options{Route: apphost.Route{Domain: testDomain}, MaxInstall: 50, Lifetime: lifetime})
}

func TestListAndUsage_AnswerThePreviewsAndWhatThePlanAllows(t *testing.T) {
	store := &fakeStore{listed: []*Preview{{ID: "pv1", AppID: testApp, Number: 4}}, counted: 2}
	service := newService(store, "web", 3)
	previews, err := service.List(context.Background(), testProject, testApp)
	if err != nil || len(previews) != 1 || previews[0].ID != "pv1" {
		t.Fatalf("%v %v", previews, err)
	}
	used, allowed, err := service.Usage(context.Background(), testProject)
	if err != nil || used != 2 || allowed != 3 {
		t.Fatalf("used %d of %d, %v", used, allowed, err)
	}
}

// The expiry follows the install's own lifetime, not the default, and a preview on its way out has none.
func TestList_TheExpiryFollowsTheConfiguredLifetimeAndIsAbsentWhileRemoving(t *testing.T) {
	pushed := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := &fakeStore{listed: []*Preview{
		{ID: "live", Status: StatusReady, UpdatedAt: pushed},
		{ID: "building", Status: StatusBuilding, UpdatedAt: pushed},
		{ID: "failed", Status: StatusFailed, UpdatedAt: pushed},
		{ID: "going", Status: StatusRemoving, UpdatedAt: pushed},
	}}
	previews, err := serviceWithLifetime(store, 3*24*time.Hour).List(context.Background(), testProject, testApp)
	if err != nil {
		t.Fatal(err)
	}
	want := pushed.Add(3 * 24 * time.Hour)
	for _, preview := range previews[:3] {
		if preview.ExpiresAt == nil || !preview.ExpiresAt.Equal(want) {
			t.Errorf("%s expires %v, want %v", preview.ID, preview.ExpiresAt, want)
		}
	}
	if previews[3].ExpiresAt != nil {
		t.Errorf("a preview being removed shows an expiry: %v", previews[3].ExpiresAt)
	}
}

func TestList_AFailedReadAnswersTheErrorAndNoPreviews(t *testing.T) {
	store := &fakeStore{listed: []*Preview{{ID: "pv1", Status: StatusReady}}, listErr: errors.New("db down")}
	previews, err := newService(store, "web", 3).List(context.Background(), testProject, testApp)
	if err == nil || previews != nil {
		t.Fatalf("%v %v", previews, err)
	}
	if store.listed[0].ExpiresAt != nil {
		t.Fatal("a preview was dressed after a failed read")
	}
}

func TestList_AnAppTheProjectDoesNotHoldIsNotFound(t *testing.T) {
	store := &fakeStore{listed: []*Preview{{ID: "pv1"}}}
	if _, err := newService(store, "web", 3).List(context.Background(), testProject, "other-app"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func removeOnRequest(store *fakeStore, apps *fakeApps, teardown *fakeTeardown) error {
	return newServiceWith(store, apps, teardown, 3, nil).RemoveOnRequest(context.Background(), testProject, testApp, "pv1")
}

func livePreview() *Preview {
	return &Preview{ID: "pv1", AppID: testApp, ProjectID: testProject, Status: StatusReady}
}

// The refusal comes from the store's claim, taken under its lock: nothing is torn down when it is refused.
func TestRemoveOnRequest_ARefusedClaimTearsNothingDown(t *testing.T) {
	store := &fakeStore{held: livePreview(), claimRefused: ErrRemoving}
	teardown := &fakeTeardown{}
	if err := removeOnRequest(store, &fakeApps{name: "web"}, teardown); !errors.Is(err, ErrRemoving) {
		t.Fatalf("err = %v", err)
	}
	if len(teardown.deleted) != 0 || len(store.deleted) != 0 {
		t.Fatalf("a second removal started: %v %v", teardown.deleted, store.deleted)
	}
}

func TestRemoveOnRequest_ALivePreviewIsClaimedThenRemovedAndAnUnknownOneIsNotFound(t *testing.T) {
	live := &fakeStore{held: livePreview()}
	if err := removeOnRequest(live, &fakeApps{name: "web"}, &fakeTeardown{}); err != nil || len(live.deleted) != 1 || len(live.removalClaims) != 1 {
		t.Fatalf("%v deleted %v claimed %v", err, live.deleted, live.removalClaims)
	}
	if len(live.released) != 0 {
		t.Fatalf("a removal that worked gave its claim back: %v", live.released)
	}
	if err := removeOnRequest(&fakeStore{}, &fakeApps{name: "web"}, &fakeTeardown{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// Nothing has started when the app is busy, so the row gets its old status back and the retry the message invites works.
func TestRemoveOnRequest_ABusyAppReleasesTheClaim(t *testing.T) {
	store := &fakeStore{held: livePreview()}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: testApp}}}
	teardown := &fakeTeardown{err: apphost.ErrAppBusy}
	err := newServiceWith(store, apps, teardown, 3, nil).RemoveOnRequest(context.Background(), testProject, testApp, "pv1")
	if !errors.Is(err, apphost.ErrAppBusy) || len(store.released) != 1 || len(store.expired) != 0 || len(store.deleted) != 0 {
		t.Fatalf("err %v released %v expired %v deleted %v", err, store.released, store.expired, store.deleted)
	}
}

// A teardown that failed midway may have started deleting the app: the row stays REMOVING, but aged past the grace so
// the next request or sweep finishes it at once, never back to READY with nothing running.
func TestRemoveOnRequest_AFailureMidwayKeepsTheRowRemovingAndDue(t *testing.T) {
	store := &fakeStore{held: livePreview()}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: testApp}}}
	teardown := &fakeTeardown{err: errors.New("the cluster dropped the delete")}
	if err := newServiceWith(store, apps, teardown, 3, nil).RemoveOnRequest(context.Background(), testProject, testApp, "pv1"); err == nil {
		t.Fatal("a failed teardown reported success")
	}
	if len(store.released) != 0 || len(store.expired) != 1 {
		t.Fatalf("released %v expired %v", store.released, store.expired)
	}
}

// The app is gone but the row could not be deleted: the same, and a retry finds no app and drops the row.
func TestRemoveOnRequest_AnAppGoneButARowThatWillNotDeleteStaysDue(t *testing.T) {
	store := &fakeStore{held: livePreview(), deleteErr: errors.New("db down")}
	if err := removeOnRequest(store, &fakeApps{name: "web"}, &fakeTeardown{}); err == nil {
		t.Fatal("a row that would not delete reported success")
	}
	if len(store.released) != 0 || len(store.expired) != 1 {
		t.Fatalf("released %v expired %v", store.released, store.expired)
	}
}

// Remove, which the sweep and an app's removal use, keeps a failed teardown REMOVING for them to finish.
func TestRemove_NeverReleasesAClaim(t *testing.T) {
	store := &fakeStore{held: livePreview()}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: testApp}}}
	_ = newServiceWith(store, apps, &fakeTeardown{err: errors.New("down")}, 3, nil).Remove(context.Background(), testProject, testApp, "pv1")
	if len(store.released) != 0 {
		t.Fatalf("released %v", store.released)
	}
}

// A client that disconnects mid-teardown cancels the request, but the claim must still be aged so the row is not
// left REMOVING and untouchable for the whole grace.
func TestRemoveOnRequest_ACancelledRequestStillAgesTheClaim(t *testing.T) {
	store := &fakeStore{held: livePreview()}
	apps := &fakeApps{name: "web", siblings: map[string]*apphost.App{"pv-pv1": {ID: "pv-pv1", ProjectID: testProject, PreviewOf: testApp}}}
	ctx, cancel := context.WithCancel(context.Background())
	teardown := &fakeTeardown{}
	teardown.onDelete = cancel
	teardown.err = errors.New("the client went away")
	err := newServiceWith(store, apps, teardown, 3, nil).RemoveOnRequest(ctx, testProject, testApp, "pv1")
	if err == nil || len(store.expired) != 1 {
		t.Fatalf("err %v expired %v", err, store.expired)
	}
}
