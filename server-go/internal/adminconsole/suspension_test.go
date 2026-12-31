package adminconsole

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

type fakeSuspensions struct {
	mu          sync.Mutex
	users       map[string]*UserRef
	owned       map[string][]OwnedApp
	recorded    map[string][]SuspendedApp
	reasons     map[string]string
	codes       map[string]ReasonCode
	mailSent    map[string]bool
	suspended   map[string]bool
	closureSent map[string]bool
	closureDone map[string]bool
	// calls is the order the store was used in.
	calls []string
}

func newFakeSuspensions() *fakeSuspensions {
	return &fakeSuspensions{
		users:       map[string]*UserRef{},
		owned:       map[string][]OwnedApp{},
		recorded:    map[string][]SuspendedApp{},
		reasons:     map[string]string{},
		codes:       map[string]ReasonCode{},
		mailSent:    map[string]bool{},
		suspended:   map[string]bool{},
		closureSent: map[string]bool{},
		closureDone: map[string]bool{},
	}
}

func (f *fakeSuspensions) FindUser(_ context.Context, id string) (*UserRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.users[id]
	if u == nil {
		return nil, nil
	}
	copied := *u
	copied.Suspended = f.suspended[id]
	copied.MailSent = f.mailSent[id]
	return &copied, nil
}

func (f *fakeSuspensions) OwnedApps(_ context.Context, userID string) ([]OwnedApp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "owned")
	return f.owned[userID], nil
}

func (f *fakeSuspensions) OwnedProjects(_ context.Context, userID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]bool{}
	out := []string{}
	for _, app := range f.owned[userID] {
		if !seen[app.ProjectID] {
			seen[app.ProjectID] = true
			out = append(out, app.ProjectID)
		}
	}
	return out, nil
}

func (f *fakeSuspensions) RecordSuspendedApps(_ context.Context, userID string, apps []SuspendedApp) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	// One row for each app, as the real table has.
	for _, app := range apps {
		if !includes(f.recorded[userID], app.ProjectID, app.AppID) {
			f.recorded[userID] = append(f.recorded[userID], app)
		}
	}
	return nil
}

func (f *fakeSuspensions) Suspend(_ context.Context, s Suspension, apps []SuspendedApp) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[s.UserID].Active = false
	f.suspended[s.UserID] = true
	f.reasons[s.UserID] = s.Reason
	f.codes[s.UserID] = s.Code
	f.calls = append(f.calls, "suspend")
	return nil
}

func (f *fakeSuspensions) ClaimMail(_ context.Context, userID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mailSent[userID] {
		return false, nil
	}
	f.mailSent[userID] = true
	return true, nil
}

func (f *fakeSuspensions) ReleaseMail(_ context.Context, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.mailSent, userID)
	return nil
}

func (f *fakeSuspensions) ClaimClosureMail(_ context.Context, userID, orgID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := userID + "/" + orgID
	if f.closureSent[key] {
		return false, nil
	}
	f.closureSent[key] = true
	return true, nil
}

func (f *fakeSuspensions) ReleaseClosureMail(_ context.Context, userID, orgID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.closureSent, userID+"/"+orgID)
	return nil
}

func (f *fakeSuspensions) MarkClosureMailSent(_ context.Context, userID, orgID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closureDone[userID+"/"+orgID] = true
	return nil
}

func (f *fakeSuspensions) ClosureMailSent(_ context.Context, userID, orgID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closureDone[userID+"/"+orgID], nil
}

func (f *fakeSuspensions) Unsuspend(_ context.Context, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[userID].Active = true
	f.suspended[userID] = false
	delete(f.mailSent, userID)
	return nil
}

func (f *fakeSuspensions) SuspendedApps(_ context.Context, userID string) ([]SuspendedApp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SuspendedApp(nil), f.recorded[userID]...), nil
}

func (f *fakeSuspensions) ForgetSuspendedApp(_ context.Context, userID, projectID, appID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := f.recorded[userID][:0:0]
	for _, app := range f.recorded[userID] {
		if app.ProjectID != projectID || app.AppID != appID {
			kept = append(kept, app)
		}
	}
	f.recorded[userID] = kept
	return nil
}

type fakeControl struct {
	mu              sync.Mutex
	paused, resumed []string
	// askedPaused are the calls for the paused app "a2": as the lifecycle, StopApp changes nothing on it.
	askedPaused []string
	failPause   map[string]error
	failResume  map[string]error
}

func (c *fakeControl) StopApp(_ context.Context, projectID, appID string) (*apphost.App, error) {
	if err := c.failPause[appID]; err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if appID == "a2" {
		c.askedPaused = append(c.askedPaused, projectID+"/"+appID)
		return &apphost.App{ID: appID, Status: apphost.StatusStopped}, nil
	}
	c.paused = append(c.paused, projectID+"/"+appID)
	return &apphost.App{ID: appID}, nil
}

func (c *fakeControl) ResumeApp(_ context.Context, projectID, appID, _ string) (*apphost.App, error) {
	if err := c.failResume[appID]; err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resumed = append(c.resumed, projectID+"/"+appID)
	return &apphost.App{ID: appID}, nil
}

type captureAudit struct {
	mu      sync.Mutex
	entries []*domain.AuditEntry
}

func (a *captureAudit) LogAudit(_ context.Context, e *domain.AuditEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, e)
	return nil
}

func newSuspensionFixture() (*SuspensionService, *fakeSuspensions, *fakeControl, *captureAudit) {
	store := newFakeSuspensions()
	store.users["victim"] = &UserRef{ID: "victim", Email: "v@mailinator.test", Role: "user", Active: true}
	store.users["boss"] = &UserRef{ID: "boss", Email: "boss@example.test", Role: "platform_admin", Active: true}
	store.owned["victim"] = []OwnedApp{
		{ProjectID: "p1", AppID: "a1", Name: "proxy", Status: apphost.StatusRunning, Replicas: 3},
		{ProjectID: "p1", AppID: "a2", Name: "idle", Status: apphost.StatusStopped, Replicas: 1},
		{ProjectID: "p2", AppID: "a3", Name: "web", Status: apphost.StatusRunning, Replicas: 2},
	}
	control := &fakeControl{failPause: map[string]error{}, failResume: map[string]error{}}
	audit := &captureAudit{}
	return NewSuspensionService(store, control, audit), store, control, audit
}

var admin = Actor{ID: "boss", IP: "203.0.113.9"}

func TestSuspendDeactivatesRecordsAndStopsRunningApps(t *testing.T) {
	svc, store, control, audit := newSuspensionFixture()

	result, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"})
	if err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if store.users["victim"].Active || !store.suspended["victim"] || store.reasons["victim"] != "proxy abuse" {
		t.Fatalf("user not suspended with reason: %+v", store.users["victim"])
	}
	if got := len(control.paused); got != 2 {
		t.Fatalf("paused %v, want the two running apps", control.paused)
	}
	recorded := store.recorded["victim"]
	if len(recorded) != 2 || recorded[0].PreviousReplicas != 3 || recorded[1].PreviousReplicas != 2 {
		t.Fatalf("previous replicas not recorded: %+v", recorded)
	}
	if len(result.AppsStopped) != 2 || len(result.AppsFailed) != 0 {
		t.Fatalf("result = %+v", result)
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != AuditActionSuspend || audit.entries[0].ResourceID != "victim" || audit.entries[0].UserID != "boss" {
		t.Fatalf("audit = %+v", audit.entries)
	}
}

// The suspension row is what refuses other members; it must exist before the
// apps are listed, or an app created in between is neither listed nor refused.
func TestSuspendWritesTheSuspensionBeforeListingTheApps(t *testing.T) {
	svc, store, _, _ := newSuspensionFixture()

	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"}); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if len(store.calls) < 2 || store.calls[0] != "suspend" || store.calls[1] != "owned" {
		t.Fatalf("store calls = %v, want the suspension first, then the app list", store.calls)
	}
}

func TestSuspendKeepsTheAccountBlockedWhenAnAppWillNotStop(t *testing.T) {
	svc, store, control, _ := newSuspensionFixture()
	control.failPause["a3"] = errors.New("cluster busy")

	result, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"})
	if err != nil {
		t.Fatalf("a failed pause must not undo the suspension: %v", err)
	}
	if store.users["victim"].Active {
		t.Fatal("account must stay suspended")
	}
	if len(result.AppsFailed) != 1 || result.AppsFailed[0].AppID != "a3" {
		t.Fatalf("failed apps = %+v", result.AppsFailed)
	}
}

func TestSuspendRefusesWithoutAReason(t *testing.T) {
	svc, store, _, _ := newSuspensionFixture()
	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "  "}); !errors.Is(err, ErrReasonRequired) {
		t.Fatalf("err = %v, want ErrReasonRequired", err)
	}
	if !store.users["victim"].Active {
		t.Fatal("nothing may change")
	}
}

func TestSuspendRefusesPlatformAccountsAndYourself(t *testing.T) {
	svc, _, _, _ := newSuspensionFixture()
	if _, err := svc.Suspend(context.Background(), Actor{ID: "other"}, "boss", Reason{Text: "x"}); !errors.Is(err, ErrProtectedAccount) {
		t.Fatalf("platform account: err = %v", err)
	}
	if _, err := svc.Suspend(context.Background(), Actor{ID: "victim"}, "victim", Reason{Text: "x"}); !errors.Is(err, ErrProtectedAccount) {
		t.Fatalf("self: err = %v", err)
	}
}

func TestSuspendUnknownUser(t *testing.T) {
	svc, _, _, _ := newSuspensionFixture()
	if _, err := svc.Suspend(context.Background(), admin, "nobody", Reason{Text: "x"}); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnsuspendRefusesWithoutAReason(t *testing.T) {
	svc, store, _, _ := newSuspensionFixture()
	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Unsuspend(context.Background(), admin, "victim", " "); !errors.Is(err, ErrReasonRequired) {
		t.Fatalf("err = %v, want ErrReasonRequired", err)
	}
	if store.users["victim"].Active {
		t.Fatal("nothing may change without a reason")
	}
}

func TestUnsuspendReactivatesAndResumesOnlyWhatSuspendStopped(t *testing.T) {
	svc, store, control, audit := newSuspensionFixture()
	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"}); err != nil {
		t.Fatal(err)
	}

	result, err := svc.Unsuspend(context.Background(), admin, "victim", "appeal verified by email")
	if err != nil {
		t.Fatalf("Unsuspend: %v", err)
	}
	if !store.users["victim"].Active || store.suspended["victim"] {
		t.Fatal("user must be active and no longer suspended")
	}
	if len(control.resumed) != 2 {
		t.Fatalf("resumed %v, want the two apps suspend stopped, not the one the user had paused", control.resumed)
	}
	if len(store.recorded["victim"]) != 0 || len(result.AppsRestored) != 2 {
		t.Fatalf("recorded = %+v result = %+v", store.recorded["victim"], result)
	}
	if last := audit.entries[len(audit.entries)-1]; last.Action != AuditActionUnsuspend || last.Details != "appeal verified by email" {
		t.Fatalf("last audit = %+v", last)
	}
}

func TestUnsuspendKeepsTheRecordOfAnAppThatDidNotResume(t *testing.T) {
	svc, store, control, _ := newSuspensionFixture()
	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	control.failResume["a1"] = errors.New("over plan")

	result, err := svc.Unsuspend(context.Background(), admin, "victim", "appeal verified by email")
	if err != nil {
		t.Fatalf("Unsuspend: %v", err)
	}
	if !store.users["victim"].Active {
		t.Fatal("account must be active even when an app cannot resume")
	}
	if len(result.AppsFailed) != 1 || len(store.recorded["victim"]) != 1 || store.recorded["victim"][0].AppID != "a1" {
		t.Fatalf("failed = %+v, kept = %+v", result.AppsFailed, store.recorded["victim"])
	}
}

type fakeCreditHold struct {
	held map[string]bool
	err  error
}

func (h fakeCreditHold) HeldForCredit(_ context.Context, projectID, appID string) (bool, error) {
	return h.held[projectID+"/"+appID], h.err
}

func TestUnsuspendLeavesAnAppStoppedThatCreditHoldsAndForgetsItsSuspensionRecord(t *testing.T) {
	svc, store, control, _ := newSuspensionFixture()
	svc.SetCreditHold(fakeCreditHold{held: map[string]bool{"p1/a1": true}})
	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	result, err := svc.Unsuspend(context.Background(), admin, "victim", "appeal verified by email")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(control.resumed, "p1/a1") || !slices.Contains(control.resumed, "p2/a3") {
		t.Fatalf("only the app credit does not hold comes back: %v", control.resumed)
	}
	if len(store.recorded["victim"]) != 0 {
		t.Fatalf("the abuse record is spent either way: %+v", store.recorded["victim"])
	}
	if len(result.AppsHeldForCredit) != 1 || result.AppsHeldForCredit[0].AppID != "a1" || len(result.AppsRestored) != 1 {
		t.Fatalf("the admin is told which app credit holds: %+v", result)
	}
}

func TestUnsuspendWhenTheCreditHoldCannotBeReadStartsNothingAndKeepsTheRecords(t *testing.T) {
	svc, store, control, _ := newSuspensionFixture()
	svc.SetCreditHold(fakeCreditHold{err: errors.New("db down")})
	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	result, err := svc.Unsuspend(context.Background(), admin, "victim", "appeal verified by email")
	if err != nil {
		t.Fatal(err)
	}
	if len(control.resumed) != 0 || len(result.AppsFailed) != 2 || len(store.recorded["victim"]) != 2 {
		t.Fatalf("unknown means not started, and unsuspending again retries: resumed %v failed %v kept %v", control.resumed, result.AppsFailed, store.recorded["victim"])
	}
	if !store.users["victim"].Active {
		t.Fatal("the account itself is active")
	}
}

func TestUnsuspendWithNothingHeldResumesEveryApp(t *testing.T) {
	svc, _, control, _ := newSuspensionFixture()
	svc.SetCreditHold(fakeCreditHold{held: map[string]bool{}})
	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Unsuspend(context.Background(), admin, "victim", "appeal verified by email"); err != nil {
		t.Fatal(err)
	}
	if len(control.resumed) != 2 {
		t.Fatalf("%v", control.resumed)
	}
}

// A paused app is handed to the lifecycle too, which ends a deploy still rolling on it (EXC-1433). It is
// neither reported as stopped nor recorded, so the unsuspend leaves it paused.
func TestSuspendHandsAPausedAppToTheLifecycleWithoutRecordingIt(t *testing.T) {
	svc, store, control, _ := newSuspensionFixture()

	result, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(control.askedPaused, []string{"p1/a2"}) {
		t.Fatalf("asked about %v, want the paused app", control.askedPaused)
	}
	for _, app := range append(result.AppsStopped, store.recorded["victim"]...) {
		if app.AppID == "a2" {
			t.Fatalf("stopped %v recorded %v: a paused app belongs in neither", result.AppsStopped, store.recorded["victim"])
		}
	}

	control.failPause = map[string]error{"a2": errors.New("the cluster is away")}
	again, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"})
	if err != nil || len(again.AppsFailed) != 1 || again.AppsFailed[0].AppID != "a2" || again.AppsFailed[0].AppName != "idle" {
		t.Fatalf("failed = %+v, %v; want the paused app named", again, err)
	}
}

// The bookkeeping of the pass that finishes a half suspension or release; suspension_finish_test.go tests it.
func (f *fakeSuspensions) NoteStop(context.Context, string) error    { return nil }
func (f *fakeSuspensions) NoteOpening(context.Context, string) error { return nil }
func (f *fakeSuspensions) CountFailedStart(context.Context, string, string, string, bool) (bool, error) {
	return false, nil
}
func (f *fakeSuspensions) HandOver(context.Context, string) error { return nil }
func (f *fakeSuspensions) FinishWork(context.Context, string, string, string) (bool, time.Time, error) {
	return false, time.Now(), nil
}
