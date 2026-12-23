package accountdelete

import (
	"context"
	"errors"
	"maps"
	"slices"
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
	mu       sync.Mutex
	holdings Holdings
	pending  *Request
	confirm  string
	fakeDeleteNowStore
	requests []Request
	purged   bool
	fakeOwedLinks
	projectsN int
	cancelled bool
	// purgeErr, when set, is what the purge answers.
	purgeErr error
	// cancelAfterList cancels the deletion right after the sweep listed it.
	cancelAfterList bool
	// restoring is a cancel's restore not yet finished; busy is a schedule's lease.
	restoring bool
	busy      bool
	queued    []string
	finished  int
	// stale are the unfinished restores the sweep claims.
	stale      []Cancelled
	queueErr   error
	restoreDue map[string]time.Time
	// releaseFailures fails that many releases before they act; negative fails every one, as a crash would.
	releaseFailures int
	releaseCalls    int
	// dbNow is the database's clock; claimedAt the last schedule's claim and unrecordedBefore what the cancel set.
	dbNow            time.Time
	claimedAt        time.Time
	unrecordedBefore time.Time
}

func (f *fakeStore) DeletionHoldings(context.Context, string) (*Holdings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.holdings
	if f.pending != nil {
		due := f.pending.DueAt
		h.PendingDue = &due
	}
	h.Restoring = f.restoring
	return &h, nil
}

func (f *fakeStore) RequestDeletion(_ context.Context, req Request) (*Revoked, error) {
	h, _ := f.DeletionHoldings(context.Background(), req.UserID)
	if req.ConfirmHash != "" && req.ConfirmHash != f.confirm {
		return nil, ErrTokenInvalid
	}
	if err := Refuse(h, req.RefuseSuspended); err != nil {
		return nil, err
	}
	deleteNow := f.applyDeleteNow(&req)
	f.requests = append(f.requests, req)
	f.pending = &req
	f.queued = nil
	f.confirm, f.confirmNow = "", false
	var scheduled []string
	for _, p := range f.holdings.Projects {
		scheduled = append(scheduled, p.ID)
	}
	return &Revoked{Email: testEmail, Sessions: 2, Keys: f.holdings.Keys, Scheduled: scheduled, DeleteNow: deleteNow,
		TakenOver: req.RequestedBy != RequestedBySelf && h.PendingDue != nil && h.PendingSelf,
		OrgOwners: map[string][]string{"org-team": {"owner@example.test"}}, OrgNames: map[string]string{"org-team": "Team"}}, nil
}

func (f *fakeStore) CancelDeletion(_ context.Context, hash string, now time.Time) (*Cancelled, error) {
	if f.pending == nil || f.pending.CancelHash != hash || !f.pending.DueAt.After(now) {
		return nil, ErrTokenInvalid
	}
	if f.busy {
		return nil, ErrBusy
	}
	if f.holdings.Suspended {
		return nil, ErrSuspended
	}
	f.cancelled = true
	f.pending = nil
	f.restoring = true
	f.unrecordedBefore = f.dbNow
	if !f.claimedAt.IsZero() {
		f.unrecordedBefore = latest(f.dbNow, f.claimedAt.Add(2*DefaultLease))
	}
	return &Cancelled{UserID: testUser, Email: testEmail, Queued: append([]string{}, f.queued...), RestoreDue: maps.Clone(f.restoreDue),
		UnrecordedBefore: f.unrecordedBefore}, nil
}

func (f *fakeStore) EndRestore(_ context.Context, userID string, settled []string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queued = slices.DeleteFunc(f.queued, func(id string) bool { return slices.Contains(settled, id) })
	if len(f.queued) > 0 {
		f.stale = []Cancelled{{UserID: userID, Queued: append([]string{}, f.queued...)}}
		return false, nil
	}
	f.restoring = false
	f.finished++
	return true, nil
}

func (f *fakeStore) StaleRestores(context.Context) ([]Cancelled, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	stale := f.stale
	f.stale = nil
	for i := range stale {
		if stale[i].RestoreDue == nil {
			stale[i].RestoreDue = maps.Clone(f.restoreDue)
		}
		stale[i].UnrecordedBefore = f.unrecordedBefore
	}
	return stale, nil
}

func (f *fakeStore) ClaimScheduling(_ context.Context, userID string) (*SchedulingClaim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending == nil || f.busy {
		return nil, nil
	}
	f.busy = true
	f.claimedAt = f.dbNow
	return &SchedulingClaim{UserID: userID, RequestedAt: f.pending.Now, Queued: append([]string{}, f.queued...)}, nil
}

func (f *fakeStore) SetQueued(_ context.Context, _ *SchedulingClaim, projectID string, queued bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.queueErr != nil {
		return f.queueErr
	}
	f.queued = slices.DeleteFunc(f.queued, func(id string) bool { return id == projectID })
	if queued {
		f.queued = append(f.queued, projectID)
	}
	return nil
}

func (f *fakeStore) ReleaseScheduling(_ context.Context, claim *SchedulingClaim, queued Queued) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releaseCalls++
	if f.releaseFailures != 0 {
		f.releaseFailures--
		return false, errors.New("connection reset")
	}
	f.busy = false
	queuedProject := queued.ProjectID
	if queued.DueAt != nil {
		if f.restoreDue == nil {
			f.restoreDue = map[string]time.Time{}
		}
		f.restoreDue[queuedProject] = *queued.DueAt
	}
	if f.pending != nil {
		return true, nil
	}
	if queuedProject != "" {
		f.restoring = true
		f.queued = append(slices.DeleteFunc(f.queued, func(id string) bool { return id == queuedProject }), queuedProject)
		f.stale = []Cancelled{{UserID: claim.UserID, Queued: append([]string{}, f.queued...)}}
	}
	return false, nil
}

func (f *fakeStore) PendingDeletions(context.Context) ([]Due, error) {
	if f.pending == nil {
		return nil, nil
	}
	var scheduled []string
	for _, p := range f.holdings.Projects {
		scheduled = append(scheduled, p.ID)
	}
	due := []Due{{UserID: f.pending.UserID, RequestedBy: f.pending.RequestedBy, DueAt: f.pending.DueAt, Scheduled: scheduled, DeleteNow: f.pending.DeleteNow}}
	if f.cancelAfterList {
		f.pending = nil
	}
	return due, nil
}

func (f *fakeStore) PurgeAccount(context.Context, string) (*Purged, error) {
	if f.pending == nil || f.pending.DueAt.After(f.dbNow) && !f.pending.DeleteNow {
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
	// duringSchedule runs while a project's stop is still running, before it is marked scheduled.
	duringSchedule func()
	// afterSchedule runs once a project is scheduled.
	afterSchedule func()
	// due is the due date of every project's scheduled deletion, and scheduledAt when it was scheduled.
	due         *time.Time
	scheduledAt *time.Time
	// restoreErr, when set, fails the next cancel of a project's deletion once.
	restoreErr error
	// afterRestore runs once a project's deletion is cancelled.
	afterRestore func()
	// scheduleErr, when set, is what a schedule answers, leaving the status as it was.
	scheduleErr error
	fakeDeleteNowProjects
}

func (p *fakeProjects) ScheduleProjectDeletion(_ context.Context, id string) (*time.Time, error) {
	p.scheduled = append(p.scheduled, id)
	if p.scheduleErr != nil {
		return nil, p.scheduleErr
	}
	if p.duringSchedule != nil {
		p.duringSchedule()
	}
	p.status[id] = string(domain.StatusPendingDeletion)
	if p.afterSchedule != nil {
		p.afterSchedule()
	}
	return p.due, nil
}

func (p *fakeProjects) CancelProjectDeletion(_ context.Context, id string) error {
	if p.restoreErr != nil {
		err := p.restoreErr
		p.restoreErr = nil
		return err
	}
	p.restored = append(p.restored, id)
	p.status[id] = string(domain.StatusPaused)
	if p.afterRestore != nil {
		p.afterRestore()
	}
	return nil
}

func (p *fakeProjects) ProjectDeletion(context.Context, string) (*time.Time, *time.Time, error) {
	return p.scheduledAt, p.due, nil
}

func (p *fakeProjects) ProjectStatus(_ context.Context, id string) (string, error) {
	return p.status[id], nil
}

type fakeNotifier struct {
	canMail     bool
	cancelToken string
	confirmTok  string
	fakeDeleteNowMail
	fakeRenewMail
	deleted []string
	teams   []string
}

func (n *fakeNotifier) CanMail() bool { return n.canMail }
func (n *fakeNotifier) DeletionRequested(_ context.Context, _ string, _ time.Time, token string) {
	n.cancelToken = token
}
func (n *fakeNotifier) DeletionConfirm(_ context.Context, _, token string, _ bool) error {
	n.confirmTok = token
	return nil
}
func (n *fakeNotifier) AccountDeleted(_ context.Context, address string) {
	n.deleted = append(n.deleted, address)
}
func (n *fakeNotifier) TeamKeysRevoked(_ context.Context, owners []string, orgName, _ string, _ []Key) {
	n.teams = append(n.teams, orgName+":"+owners[0])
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
	due := testNow.Add(GracePeriod)
	scheduledAt := testNow
	hs := &harness{store: &fakeStore{holdings: h, dbNow: testNow}, projects: &fakeProjects{status: map[string]string{}, due: &due, scheduledAt: &scheduledAt},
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
	out, err := h.svc.Request(context.Background(), testUser, false)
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
			_, err := h.svc.Request(context.Background(), testUser, false)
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
	if _, err := h.svc.Request(context.Background(), testUser, false); !errors.Is(err, ErrMailUnavailable) {
		t.Fatalf("got %v", err)
	}
	if len(h.store.requests) != 0 {
		t.Fatal("a request with no way to mail the cancel link was recorded")
	}
}

func TestConfirm_PasswordlessNeedsTheMailedToken(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	if err := h.svc.StartConfirm(ctx, &domain.User{ID: testUser, Email: testEmail}, false); err != nil {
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
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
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
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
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
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
		t.Fatal(err)
	}
	if r := h.svc.RunDue(ctx); r.Purged != 0 || h.store.purged {
		t.Fatalf("purged inside the grace period: %+v", r)
	}
	h.svc.SetClock(func() time.Time { return testNow.Add(GracePeriod) })
	h.store.dbNow = testNow.Add(GracePeriod)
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
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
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

// A takeover is audited apart, so the customer's request row stays the one the 9 days are counted from.
func TestAdminDelete_TakingOverTheHoldersDeletionIsNotRecordedAsANewRequest(t *testing.T) {
	due, holdings := testNow, soloHoldings()
	holdings.Suspended, holdings.PendingDue, holdings.PendingSelf = true, &due, true
	h := newHarness(holdings)
	if _, err := h.svc.AdminDelete(context.Background(), testUser, testAdmin); err != nil {
		t.Fatal(err)
	}
	if len(h.audit.actions) == 0 || h.audit.actions[0] != AuditTakenOver {
		t.Fatalf("audit %v", h.audit.actions)
	}
}

// Those that ended are recorded, and each that did not is counted.
func TestRunDue_CountsEveryHoldThatCouldNotBeEnded(t *testing.T) {
	h := newHarness(soloHoldings())
	h.store.expired = []string{"u-ended"}
	h.store.expireErr = errors.Join(errors.New("one"), errors.New("two"))
	report := h.svc.RunDue(context.Background())
	if report.Failed != 2 || !slices.Contains(h.audit.actions, AuditHeldExpired) {
		t.Fatalf("report %+v audit %v", report, h.audit.actions)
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

// A cancel that lands, its wait for the lease run out, while a project is being scheduled stops the rest,
// and the schedule takes back the project it had queued.
func TestRequest_CancelDuringSchedulingStopsTheRest(t *testing.T) {
	h := newHarness(threeProjects())
	h.projects.afterSchedule = func() {
		h.store.mu.Lock()
		h.store.pending = nil
		h.store.mu.Unlock()
	}
	if _, err := h.svc.Request(context.Background(), testUser, false); err != nil {
		t.Fatal(err)
	}
	if len(h.projects.scheduled) != 1 {
		t.Fatalf("scheduled %v after the cancel, want only the one before it", h.projects.scheduled)
	}
	if len(h.projects.restored) != 0 || !h.store.restoring || !slices.Contains(h.store.queued, "proj-1") {
		t.Fatalf("restored %v queued %v: the queued project goes to the restore, not restored on the side", h.projects.restored, h.store.queued)
	}
	h.svc.RunDue(context.Background())
	if len(h.projects.restored) != 1 || h.projects.restored[0] != "proj-1" || h.store.restoring {
		t.Fatalf("restored %v restoring %v, want the sweep to bring the queued project back", h.projects.restored, h.store.restoring)
	}
}

// A cancel while a project is being scheduled answers busy and restores nothing; the link stays good.
func TestCancel_WhileSchedulingAnswersBusy(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	var busyErr error
	h.projects.afterSchedule = func() { _, busyErr = h.store.CancelDeletion(ctx, h.store.pending.CancelHash, testNow) }
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(busyErr, ErrBusy) || h.store.cancelled {
		t.Fatalf("cancel during the schedule: %v", busyErr)
	}
	if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
		t.Fatalf("the same link afterwards: %v", err)
	}
}

// The sweep lists a deletion, then a cancel commits before it schedules: it schedules nothing.
func TestRunDue_DoesNotScheduleACancelledDeletion(t *testing.T) {
	h := newHarness(threeProjects())
	h.svc.SetBackground(func(func()) {})
	if _, err := h.svc.Request(context.Background(), testUser, false); err != nil {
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
			if _, err := h.svc.Request(ctx, testUser, false); err != nil {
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

// A live project needs nothing back and still counts as restored: here the deletion's stop failed part
// way and put it back, so it stayed queued.
func TestCancel_LiveProjectCountsAsRestored(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	h.projects.scheduleErr = ErrProjectStopFailed
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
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

// A schedule that did not act on the project (another operation holds it) takes it back off the queued
// list: a cancel restores nothing the deletion did not move.
func TestSchedule_FailureLeavesTheProjectUnqueued(t *testing.T) {
	h := newHarness(soloHoldings())
	h.projects.scheduleErr = errors.New("an operation is already running on the project")
	if _, err := h.svc.Request(context.Background(), testUser, false); err != nil {
		t.Fatal(err)
	}
	if len(h.store.queued) != 0 || h.store.busy {
		t.Fatalf("queued %v busy %v after a schedule that did nothing", h.store.queued, h.store.busy)
	}
}

// A project the deletion cannot record as queued is not scheduled: a cancel would not know to restore it.
func TestSchedule_UnrecordedProjectIsNotScheduled(t *testing.T) {
	h := newHarness(soloHoldings())
	h.store.queueErr = errors.New("connection refused")
	if _, err := h.svc.Request(context.Background(), testUser, false); err != nil {
		t.Fatal(err)
	}
	if len(h.projects.scheduled) != 0 || h.store.busy {
		t.Fatalf("scheduled %v busy %v", h.projects.scheduled, h.store.busy)
	}
}

// Another schedule holding the lease stops this one; the sweep's next pass schedules the rest.
func TestSchedule_LeasedElsewhereSchedulesNothing(t *testing.T) {
	h := newHarness(threeProjects())
	h.svc.SetBackground(func(func()) {})
	if _, err := h.svc.Request(context.Background(), testUser, false); err != nil {
		t.Fatal(err)
	}
	h.store.busy = true
	h.svc.RunDue(context.Background())
	if len(h.projects.scheduled) != 0 {
		t.Fatalf("scheduled %v under another schedule's lease", h.projects.scheduled)
	}
}

// A cancel ends its restore, so a new request is taken; until then a request is refused.
func TestCancel_RequestWaitsForTheRestore(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
		t.Fatal(err)
	}
	var during error
	h.projects.afterRestore = func() { _, during = h.svc.Request(ctx, testUser, false) }
	if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(during, ErrRestoring) || h.store.finished != 1 {
		t.Fatalf("request during the restore: %v, restores finished %d", during, h.store.finished)
	}
	h.projects.afterRestore = nil
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
		t.Fatalf("request after the restore: %v", err)
	}
}

// The sweep finishes a restore whose cancel stopped part way: the queued projects come back and the
// account takes a request again.
func TestRunDue_FinishesAnUnfinishedRestore(t *testing.T) {
	h := newHarness(soloHoldings())
	due := testNow.Add(GracePeriod)
	h.projects.due = &due
	h.projects.status[testProj] = string(domain.StatusPendingDeletion)
	h.store.restoring = true
	h.store.stale = []Cancelled{{UserID: testUser, Queued: []string{testProj}, RestoreDue: map[string]time.Time{testProj: due}}}
	h.svc.RunDue(context.Background())
	if len(h.projects.restored) != 1 || h.store.restoring || h.store.finished != 1 {
		t.Fatalf("restored %v restoring %v finished %d", h.projects.restored, h.store.restoring, h.store.finished)
	}
}

// A project an earlier stop left part way stays queued when a later retry fails for another reason.
func TestSchedule_RetryFailureKeepsAnEarlierQueuedProject(t *testing.T) {
	h := newHarness(soloHoldings())
	h.projects.scheduleErr = ErrProjectStopFailed
	if _, err := h.svc.Request(context.Background(), testUser, false); err != nil {
		t.Fatal(err)
	}
	h.projects.scheduleErr = errors.New("an operation is already running on the project")
	h.svc.RunDue(context.Background())
	if len(h.projects.scheduled) != 2 || !slices.Contains(h.store.queued, testProj) {
		t.Fatalf("scheduled %v queued %v", h.projects.scheduled, h.store.queued)
	}
}

// A restore that failed keeps the deletion restoring and the sweep retries it until the project is back.
func TestCancel_FailedRestoreStaysOpenUntilTheSweepRetries(t *testing.T) {
	h := newHarness(soloHoldings())
	ctx := context.Background()
	if _, err := h.svc.Request(ctx, testUser, false); err != nil {
		t.Fatal(err)
	}
	h.projects.restoreErr = errors.New("project limit reached")
	if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
		t.Fatal(err)
	}
	if !h.store.restoring || h.store.finished != 0 || len(h.projects.restored) != 0 {
		t.Fatalf("restoring %v finished %d restored %v after a failed restore", h.store.restoring, h.store.finished, h.projects.restored)
	}
	h.svc.RunDue(ctx)
	if len(h.projects.restored) != 1 || h.store.restoring || h.store.finished != 1 {
		t.Fatalf("restored %v restoring %v finished %d after the sweep", h.projects.restored, h.store.restoring, h.store.finished)
	}
}

// A project that is gone or being deleted cannot come back: the restore ends rather than stay open for good.
func TestCancel_GoneProjectEndsTheRestore(t *testing.T) {
	for _, status := range []string{"", string(domain.StatusDeleting)} {
		t.Run("status "+status, func(t *testing.T) {
			h := newHarness(soloHoldings())
			ctx := context.Background()
			if _, err := h.svc.Request(ctx, testUser, false); err != nil {
				t.Fatal(err)
			}
			h.projects.status[testProj] = status
			if _, err := h.svc.Cancel(ctx, h.mail.cancelToken); err != nil {
				t.Fatal(err)
			}
			if h.store.restoring || h.store.finished != 1 {
				t.Fatalf("restoring %v finished %d", h.store.restoring, h.store.finished)
			}
		})
	}
}
