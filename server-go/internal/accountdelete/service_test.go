package accountdelete

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	testUser  = "user-a"
	testAdmin = "admin-1"
	testEmail = "a@example.test"
	testProj  = "proj-solo1"
)

var testNow = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

// fakeStore keeps one account's deletion in memory and refuses as the real store does.
type fakeStore struct {
	mu        sync.Mutex
	holdings  Holdings
	pending   *Request
	confirm   string
	requests  []Request
	purged    bool
	projectsN int
	cancelled bool
	// purgeErr, when set, is what the purge answers.
	purgeErr error
	// cancelAfterList cancels the deletion right after the sweep listed it.
	cancelAfterList bool
}

func (f *fakeStore) DeletionHoldings(context.Context, string) (*Holdings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.holdings
	if f.pending != nil {
		due := f.pending.DueAt
		h.PendingDue = &due
	}
	return &h, nil
}

func (f *fakeStore) SaveDeletionConfirm(_ context.Context, _, hash string, _ time.Time) error {
	f.confirm = hash
	return nil
}

func (f *fakeStore) RequestDeletion(_ context.Context, req Request) (*Revoked, error) {
	h, _ := f.DeletionHoldings(context.Background(), req.UserID)
	if req.ConfirmHash != "" && req.ConfirmHash != f.confirm {
		return nil, ErrTokenInvalid
	}
	if err := Refuse(h, req.RefuseSuspended); err != nil {
		return nil, err
	}
	f.requests = append(f.requests, req)
	f.pending = &req
	f.confirm = ""
	var scheduled []string
	for _, p := range f.holdings.Projects {
		scheduled = append(scheduled, p.ID)
	}
	return &Revoked{Email: testEmail, Sessions: 2, Keys: f.holdings.Keys, Scheduled: scheduled,
		OrgOwners: map[string][]string{"org-team": {"owner@example.test"}}, OrgNames: map[string]string{"org-team": "Team"}}, nil
}

func (f *fakeStore) CancelDeletion(_ context.Context, hash string, now time.Time) (*Cancelled, error) {
	if f.pending == nil || f.pending.CancelHash != hash || !f.pending.DueAt.After(now) {
		return nil, ErrTokenInvalid
	}
	if f.holdings.Suspended {
		return nil, ErrSuspended
	}
	f.cancelled = true
	scheduled := []string{}
	for _, p := range f.holdings.Projects {
		scheduled = append(scheduled, p.ID)
	}
	f.pending = nil
	return &Cancelled{UserID: testUser, Email: testEmail, Scheduled: scheduled}, nil
}

func (f *fakeStore) PendingDeletions(context.Context) ([]Due, error) {
	if f.pending == nil {
		return nil, nil
	}
	var scheduled []string
	for _, p := range f.holdings.Projects {
		scheduled = append(scheduled, p.ID)
	}
	due := []Due{{UserID: f.pending.UserID, RequestedBy: f.pending.RequestedBy, DueAt: f.pending.DueAt, Scheduled: scheduled}}
	if f.cancelAfterList {
		f.pending = nil
	}
	return due, nil
}

func (f *fakeStore) HoldPending(context.Context, string) (bool, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pending != nil, func() {}, nil
}

func (f *fakeStore) PurgeAccount(_ context.Context, _ string, now time.Time) (*Purged, error) {
	if f.pending == nil || f.pending.DueAt.After(now) {
		return nil, ErrNotDue
	}
	if f.purgeErr != nil {
		return nil, f.purgeErr
	}
	if f.projectsN > 0 {
		return nil, ErrProjectsRemain
	}
	f.purged = true
	return &Purged{UserID: testUser, Email: testEmail}, nil
}

type fakeProjects struct {
	status    map[string]string
	scheduled []string
	restored  []string
	// afterSchedule runs once a project is scheduled.
	afterSchedule func()
}

func (p *fakeProjects) ScheduleProjectDeletion(_ context.Context, id string) error {
	p.scheduled = append(p.scheduled, id)
	p.status[id] = string(domain.StatusPendingDeletion)
	if p.afterSchedule != nil {
		p.afterSchedule()
	}
	return nil
}

func (p *fakeProjects) CancelProjectDeletion(_ context.Context, id string) error {
	p.restored = append(p.restored, id)
	p.status[id] = string(domain.StatusPaused)
	return nil
}

func (p *fakeProjects) ProjectStatus(_ context.Context, id string) (string, error) {
	return p.status[id], nil
}

type fakeNotifier struct {
	canMail     bool
	cancelToken string
	confirmTok  string
	deleted     []string
	teams       []string
}

func (n *fakeNotifier) CanMail() bool { return n.canMail }
func (n *fakeNotifier) DeletionRequested(_ context.Context, _ string, _ time.Time, token string) {
	n.cancelToken = token
}
func (n *fakeNotifier) DeletionConfirm(_ context.Context, _, token string) error {
	n.confirmTok = token
	return nil
}
func (n *fakeNotifier) AccountDeleted(_ context.Context, address string) {
	n.deleted = append(n.deleted, address)
}
func (n *fakeNotifier) TeamKeysRevoked(_ context.Context, owners []string, orgName, _ string, _ []Key) {
	n.teams = append(n.teams, orgName+":"+owners[0])
}

type fakeAuditor struct {
	actions []string
	details []map[string]any
}

func (a *fakeAuditor) Audit(_ context.Context, action, _, _ string, details map[string]any) {
	a.actions = append(a.actions, action)
	a.details = append(a.details, details)
}

type harness struct {
	svc      *Service
	store    *fakeStore
	projects *fakeProjects
	mail     *fakeNotifier
	audit    *fakeAuditor
	forgot   []string
}

func newHarness(h Holdings) *harness {
	hs := &harness{store: &fakeStore{holdings: h}, projects: &fakeProjects{status: map[string]string{}},
		mail: &fakeNotifier{canMail: true}, audit: &fakeAuditor{}}
	for _, p := range h.Projects {
		hs.projects.status[p.ID] = string(domain.StatusActive)
	}
	hs.svc = NewService(Deps{Store: hs.store, Projects: hs.projects, Notifier: hs.mail, Auditor: hs.audit,
		ForgetMFA: func(_ context.Context, id string) error { hs.forgot = append(hs.forgot, id); return nil }})
	hs.svc.SetClock(func() time.Time { return testNow })
	hs.svc.SetBackground(func(work func()) { work() })
	return hs
}

func soloHoldings() Holdings {
	return Holdings{
		Orgs:     []Org{{ID: "org-solo", Name: "Mine"}},
		Projects: []Project{{ID: testProj, OrgID: "org-solo", Status: string(domain.StatusActive)}},
		Keys:     []Key{{Kind: KeyS3, ID: "s3-1", OrgID: "org-team", ProjectID: "proj-team"}},
	}
}

func TestRequest_SchedulesSoloProjectsAndMailsACancelLink(t *testing.T) {
	h := newHarness(soloHoldings())
	out, err := h.svc.Request(context.Background(), testUser)
	if err != nil {
		t.Fatal(err)
	}
	if want := testNow.Add(GracePeriod); !out.DueAt.Equal(want) {
		t.Fatalf("due %v, want the 7-day grace %v", out.DueAt, want)
	}
	if len(h.projects.scheduled) != 1 || h.projects.scheduled[0] != testProj {
		t.Fatalf("scheduled %v, want the solo org's project", h.projects.scheduled)
	}
	req := h.store.requests[0]
	if !req.RefuseSuspended || req.RequestedBy != RequestedBySelf {
		t.Fatalf("a self request must refuse a suspended account: %+v", req)
	}
	if h.mail.cancelToken == "" || HashToken(h.mail.cancelToken) != req.CancelHash {
		t.Fatal("the mailed cancel token does not match the stored digest")
	}
	if len(h.mail.teams) != 1 || h.mail.teams[0] != "Team:owner@example.test" {
		t.Fatalf("team owners mailed %v", h.mail.teams)
	}
	if len(h.audit.actions) != 1 || h.audit.actions[0] != AuditRequested {
		t.Fatalf("audit %v", h.audit.actions)
	}
}

func TestRequest_RefusesWhatBlocksIt(t *testing.T) {
	shared := soloHoldings()
	shared.Orgs = append(shared.Orgs, Org{ID: "org-team", Name: "Team", OtherMembers: 2})
	protected := soloHoldings()
	protected.Projects[0].Protected = true
	suspended := soloHoldings()
	suspended.Suspended = true
	lastAdmin := soloHoldings()
	lastAdmin.LastAdmin = true
	unscheduled := soloHoldings()
	unscheduled.Unscheduled = []Project{{ID: "prj-empty", OrgID: "org-solo"}}
	cases := []struct {
		name     string
		holdings Holdings
		check    func(error) bool
	}{
		{"shared org", shared, func(err error) bool {
			var e *SharedOrgsError
			return errors.As(err, &e) && len(e.Orgs) == 1 && e.Orgs[0].ID == "org-team"
		}},
		{"protected project", protected, func(err error) bool { var e *ProtectedProjectsError; return errors.As(err, &e) }},
		{"project it cannot schedule", unscheduled, func(err error) bool {
			var e *UnscheduledProjectsError
			return errors.As(err, &e) && len(e.Projects) == 1 && e.Projects[0].ID == "prj-empty"
		}},
		{"suspended", suspended, func(err error) bool { return errors.Is(err, ErrSuspended) }},
		{"last admin", lastAdmin, func(err error) bool { return errors.Is(err, ErrLastAdmin) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(c.holdings)
			_, err := h.svc.Request(context.Background(), testUser)
			if !c.check(err) {
				t.Fatalf("got %v", err)
			}
			if len(h.projects.scheduled) != 0 || h.mail.cancelToken != "" || len(h.store.requests) != 0 {
				t.Fatal("a refused request changed something")
			}
		})
	}
}

func TestRequest_RefusedWithoutMail(t *testing.T) {
	h := newHarness(soloHoldings())
	h.mail.canMail = false
	if _, err := h.svc.Request(context.Background(), testUser); !errors.Is(err, ErrMailUnavailable) {
		t.Fatalf("got %v", err)
	}
	if len(h.store.requests) != 0 {
		t.Fatal("a request with no way to mail the cancel link was recorded")
	}
}

func TestConfirm_PasswordlessNeedsTheMailedToken(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	if err := h.svc.StartConfirm(ctx, &domain.User{ID: testUser, Email: testEmail}); err != nil {
		t.Fatal(err)
	}
	if h.mail.confirmTok == "" || len(h.store.requests) != 0 {
		t.Fatal("starting the confirmation must mail a token and delete nothing")
	}
	if _, err := h.svc.Confirm(ctx, testUser, "wrong"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("wrong token: %v", err)
	}
	if _, err := h.svc.Confirm(ctx, testUser, h.mail.confirmTok); err != nil {
		t.Fatal(err)
	}
	if len(h.store.requests) != 1 || h.store.requests[0].ConfirmHash != HashToken(h.mail.confirmTok) {
		t.Fatal("the confirmed request must spend the mailed token")
	}
}

func TestCancel_InsideGraceRestoresTheProjects(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	if _, err := h.svc.Request(ctx, testUser); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Cancel(ctx, "not-the-token"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("wrong token: %v", err)
	}
	if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	if len(h.projects.restored) != 1 || h.projects.restored[0] != testProj {
		t.Fatalf("restored %v", h.projects.restored)
	}
	if h.audit.actions[len(h.audit.actions)-1] != AuditCancelled {
		t.Fatalf("audit %v", h.audit.actions)
	}
}

func TestCancel_AfterGraceRefused(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	if _, err := h.svc.Request(ctx, testUser); err != nil {
		t.Fatal(err)
	}
	h.svc.SetClock(func() time.Time { return testNow.Add(GracePeriod + time.Minute) })
	if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("got %v", err)
	}
	if len(h.projects.restored) != 0 {
		t.Fatal("a late cancel restored a project")
	}
}

func TestRunDue_WaitsForProjectsThenPurges(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	if _, err := h.svc.Request(ctx, testUser); err != nil {
		t.Fatal(err)
	}
	if r := h.svc.RunDue(ctx); r.Purged != 0 || h.store.purged {
		t.Fatalf("purged inside the grace period: %+v", r)
	}
	h.svc.SetClock(func() time.Time { return testNow.Add(GracePeriod) })
	h.store.projectsN = 1
	if r := h.svc.RunDue(ctx); r.Waiting != 1 || h.store.purged {
		t.Fatalf("purged while a project remains: %+v", r)
	}
	h.store.projectsN = 0
	if r := h.svc.RunDue(ctx); r.Purged != 1 || !h.store.purged {
		t.Fatalf("not purged once due and empty: %+v", r)
	}
	if len(h.forgot) != 1 || len(h.mail.deleted) != 1 || h.audit.actions[len(h.audit.actions)-1] != AuditDeleted {
		t.Fatalf("after purge: forgot %v mailed %v audit %v", h.forgot, h.mail.deleted, h.audit.actions)
	}
}

func TestRunDue_ReschedulesAProjectWhoseScheduleFailed(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	h.svc.SetBackground(func(func()) {})
	if _, err := h.svc.Request(ctx, testUser); err != nil {
		t.Fatal(err)
	}
	h.svc.RunDue(ctx)
	if len(h.projects.scheduled) != 1 {
		t.Fatalf("the sweep did not schedule the project: %v", h.projects.scheduled)
	}
	h.svc.RunDue(ctx)
	if len(h.projects.scheduled) != 1 {
		t.Fatal("a project already pending deletion was scheduled again")
	}
}

func TestAdminDelete_NoProjectsDeletesNow(t *testing.T) {
	holdings := soloHoldings()
	holdings.Projects = nil
	holdings.Suspended = true
	h := newHarness(holdings)
	out, err := h.svc.AdminDelete(context.Background(), testUser, testAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Deleted || !h.store.purged {
		t.Fatal("an admin delete of an account with no projects must remove it in the call, suspended or not")
	}
	req := h.store.requests[0]
	if req.CancelHash != "" || req.RefuseSuspended || req.RequestedBy != testAdmin || !req.DueAt.Equal(testNow) {
		t.Fatalf("admin request %+v", req)
	}
	if h.mail.cancelToken != "" {
		t.Fatal("an admin delete mailed a cancel link")
	}
}

func TestAdminDelete_WithProjectsWaitsForTheirGrace(t *testing.T) {
	h := newHarness(soloHoldings())
	h.store.projectsN = 1
	out, err := h.svc.AdminDelete(context.Background(), testUser, testAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if out.Deleted || h.store.purged || len(h.projects.scheduled) != 1 {
		t.Fatalf("out %+v purged %v scheduled %v", out, h.store.purged, h.projects.scheduled)
	}
}

func TestTeamKeys_ExcludesSoloOrgKeys(t *testing.T) {
	h := Holdings{Orgs: []Org{{ID: "solo"}, {ID: "team", OtherMembers: 1}},
		Keys: []Key{{ID: "k-solo", OrgID: "solo"}, {ID: "k-team", OrgID: "team"}, {ID: "k-other", OrgID: "elsewhere"}}}
	got := h.TeamKeys()
	if len(got) != 2 || got[0].ID != "k-team" || got[1].ID != "k-other" {
		t.Fatalf("team keys %v", got)
	}
}

func threeProjects() Holdings {
	holdings := soloHoldings()
	holdings.Projects = []Project{{ID: "proj-1", OrgID: "org-solo"}, {ID: "proj-2", OrgID: "org-solo"}, {ID: "proj-3", OrgID: "org-solo"}}
	return holdings
}

// A cancel that lands while the projects are being scheduled stops the rest: none is scheduled after it.
func TestRequest_CancelDuringSchedulingStopsTheRest(t *testing.T) {
	h := newHarness(threeProjects())
	h.projects.afterSchedule = func() {
		// The cancel commits while the first project is being scheduled.
		h.store.mu.Lock()
		h.store.pending = nil
		h.store.mu.Unlock()
	}
	if _, err := h.svc.Request(context.Background(), testUser); err != nil {
		t.Fatal(err)
	}
	if len(h.projects.scheduled) != 1 {
		t.Fatalf("scheduled %v after the cancel, want only the one before it", h.projects.scheduled)
	}
}

// The sweep lists a deletion, then a cancel commits before it schedules: it schedules nothing.
func TestRunDue_DoesNotScheduleACancelledDeletion(t *testing.T) {
	h := newHarness(threeProjects())
	h.svc.SetBackground(func(func()) {})
	if _, err := h.svc.Request(context.Background(), testUser); err != nil {
		t.Fatal(err)
	}
	h.store.cancelAfterList = true
	h.svc.RunDue(context.Background())
	if len(h.projects.scheduled) != 0 {
		t.Fatalf("the sweep scheduled %v for a cancelled deletion", h.projects.scheduled)
	}
}

// A project the cancel finds anywhere but pending deletion or live is not reported as restored.
func TestCancel_ReportsProjectsItCouldNotRestore(t *testing.T) {
	cases := []string{string(domain.StatusPausing), string(domain.StatusDeleting), ""}
	for _, status := range cases {
		t.Run("status "+status, func(t *testing.T) {
			h := newHarness(soloHoldings())
			ctx := context.Background()
			if _, err := h.svc.Request(ctx, testUser); err != nil {
				t.Fatal(err)
			}
			h.projects.status[testProj] = status
			if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
				t.Fatal(err)
			}
			details := h.audit.details[len(h.audit.details)-1]
			notRestored, _ := details["projectsNotRestored"].([]string)
			if details["projectsRestored"] != 0 || len(notRestored) != 1 {
				t.Fatalf("audit %v, want the %q project reported as not restored", details, status)
			}
		})
	}
}

// A live project needs nothing back and still counts as restored.
func TestCancel_LiveProjectCountsAsRestored(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	h.svc.SetBackground(func(func()) {})
	if _, err := h.svc.Request(ctx, testUser); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	if details := h.audit.details[len(h.audit.details)-1]; details["projectsRestored"] != 1 || len(h.projects.restored) != 0 {
		t.Fatalf("audit %v restored %v", details, h.projects.restored)
	}
}

// The admin delete has acted once the request is recorded; a purge that must wait answers pending, not an error.
func TestAdminDelete_PurgeThatMustWaitAnswersPending(t *testing.T) {
	for _, waitErr := range []error{ErrProjectsRemain, ErrOrgShared, ErrNotDue} {
		t.Run(waitErr.Error(), func(t *testing.T) {
			holdings := soloHoldings()
			holdings.Projects = nil
			h := newHarness(holdings)
			h.store.purgeErr = waitErr
			out, err := h.svc.AdminDelete(context.Background(), testUser, testAdmin)
			if err != nil {
				t.Fatalf("got %v, want a pending answer", err)
			}
			if out.Deleted {
				t.Fatal("reported deleted while the purge waits")
			}
		})
	}
}
