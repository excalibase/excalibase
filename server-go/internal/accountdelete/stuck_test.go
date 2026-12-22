package accountdelete

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeStuck is the stuck-deletion store: a list, the claim, and what was asked of it.
type fakeStuck struct {
	list       []Stuck
	listErr    error
	listedWith time.Duration
	claimed    map[string]int
	claimErr   error
	// alreadyClaimed answers every claim as lost to another replica.
	alreadyClaimed bool
	released       []string
	address        string
}

func (f *fakeStuck) StuckDeletions(_ context.Context, after time.Duration) ([]Stuck, error) {
	f.listedWith = after
	return f.list, f.listErr
}

func (f *fakeStuck) ClaimStuckNotice(_ context.Context, userID string, _ time.Duration) (string, bool, error) {
	if f.claimErr != nil {
		return "", false, f.claimErr
	}
	if f.alreadyClaimed {
		return "", false, nil
	}
	if f.claimed == nil {
		f.claimed = map[string]int{}
	}
	f.claimed[userID]++
	return f.address, true, nil
}

func (f *fakeStuck) ReleaseStuckNotice(_ context.Context, userID string) error {
	f.released = append(f.released, userID)
	return nil
}

type fakeStuckMail struct {
	canMail bool
	sendErr error
	sent    []StuckNotice
	to      []string
}

func (m *fakeStuckMail) CanMail() bool { return m.canMail }
func (m *fakeStuckMail) DeletionStuck(_ context.Context, address string, notice StuckNotice) error {
	if m.sendErr != nil {
		return m.sendErr
	}
	m.to = append(m.to, address)
	m.sent = append(m.sent, notice)
	return nil
}

type fakeStuckAlerts struct {
	calls [][]Stuck
}

func (a *fakeStuckAlerts) SyncStuck(_ context.Context, stuck []Stuck) {
	a.calls = append(a.calls, stuck)
}

type stuckWorld struct {
	*harness
	stuck  *fakeStuck
	mail   *fakeStuckMail
	alerts *fakeStuckAlerts
}

func newStuckWorld(list ...Stuck) *stuckWorld {
	w := &stuckWorld{harness: newHarness(soloHoldings()), stuck: &fakeStuck{list: list, address: testEmail},
		mail: &fakeStuckMail{canMail: true}, alerts: &fakeStuckAlerts{}}
	w.svc.deps.Stuck, w.svc.deps.StuckMail, w.svc.deps.StuckAlerts = w.stuck, w.mail, w.alerts
	return w
}

var projectBlocker = Blocker{Kind: BlockerProject, ProjectID: "prj-a", ProjectName: "Shop", OrgID: "org-1", OrgName: "Mine", Status: "FAILED", Failure: "namespace stuck terminating"}

func deleteNowStuck() Stuck {
	return Stuck{UserID: testUser, Email: testEmail, DeleteNow: true, RequestedAt: testNow.Add(-30 * time.Hour), DueAt: testNow.Add(-30 * time.Hour),
		PastDue: 30 * time.Hour, Age: 30 * time.Hour, Blockers: []Blocker{projectBlocker}}
}

func TestRunDue_ReadsStuckPastTheDayAndHandsThemToTheAlerts(t *testing.T) {
	w := newStuckWorld(deleteNowStuck())
	report := w.svc.RunDue(context.Background())
	if w.stuck.listedWith != StuckAfter || StuckAfter != 24*time.Hour {
		t.Fatalf("listed with %v, want the 24 hour rule", w.stuck.listedWith)
	}
	if report.Stuck != 1 || len(w.alerts.calls) != 1 || len(w.alerts.calls[0]) != 1 || w.alerts.calls[0][0].UserID != testUser {
		t.Fatalf("report %+v, alert syncs %+v: want the one stuck deletion handed to the alerts", report, w.alerts.calls)
	}
}

func TestRunDue_AnEmptyListStillSyncsSoOpenAlertsClose(t *testing.T) {
	w := newStuckWorld()
	w.svc.RunDue(context.Background())
	if len(w.alerts.calls) != 1 || len(w.alerts.calls[0]) != 0 {
		t.Fatalf("alert syncs %+v: an empty list must still reach the alerts, or a finished deletion's alert never closes", w.alerts.calls)
	}
}

func TestRunDue_AListThatCannotBeReadClosesNoAlert(t *testing.T) {
	w := newStuckWorld()
	w.stuck.listErr = errors.New("connection reset")
	report := w.svc.RunDue(context.Background())
	if len(w.alerts.calls) != 0 {
		t.Fatalf("alert syncs %+v: a failed read says nothing about the deletions, so no alert may be closed on it", w.alerts.calls)
	}
	if report.Failed != 1 {
		t.Fatalf("report %+v, want the failed read counted", report)
	}
}

func TestRunDue_WithoutAStuckStoreNothingIsRead(t *testing.T) {
	h := newHarness(soloHoldings())
	if report := h.svc.RunDue(context.Background()); report.Stuck != 0 || report.Failed != 0 {
		t.Fatalf("report %+v", report)
	}
}

func TestStuckHolder_DeleteNowIsToldOnceInTheirOwnWords(t *testing.T) {
	w := newStuckWorld(deleteNowStuck())
	w.svc.RunDue(context.Background())
	if len(w.mail.sent) != 1 || w.mail.to[0] != testEmail {
		t.Fatalf("mails %+v to %v, want one to the holder", w.mail.sent, w.mail.to)
	}
	if got := w.mail.sent[0].Projects; len(got) != 1 || got[0] != "Shop" {
		t.Fatalf("the notice names %v, want the project by its name", got)
	}
	notice := strings.Join(append(w.mail.sent[0].Projects, w.mail.sent[0].Orgs...), " ")
	for _, internal := range []string{"prj-a", "FAILED", "namespace", "terminating"} {
		if strings.Contains(notice, internal) {
			t.Fatalf("the notice %q carries %q, which the customer must never see", notice, internal)
		}
	}
	if countAction(w.audit.actions, AuditStuckNotified) != 1 {
		t.Fatalf("audit %v, want the notice recorded once", w.audit.actions)
	}
}

func TestStuckHolder_TheClaimIsTakenBeforeTheSendAndALostClaimSendsNothing(t *testing.T) {
	w := newStuckWorld(deleteNowStuck())
	w.stuck.alreadyClaimed = true
	w.svc.RunDue(context.Background())
	if len(w.mail.sent) != 0 {
		t.Fatalf("sent %v after losing the claim to another replica", w.mail.sent)
	}
	// Two passes with the claim held send once: the second pass reads the settled flag.
	w = newStuckWorld(deleteNowStuck())
	w.svc.RunDue(context.Background())
	again := deleteNowStuck()
	again.Notified = true
	w.stuck.list = []Stuck{again}
	w.svc.RunDue(context.Background())
	if len(w.mail.sent) != 1 || w.stuck.claimed[testUser] != 1 {
		t.Fatalf("sent %d mails after %d claims over two passes, want 1 and 1", len(w.mail.sent), w.stuck.claimed[testUser])
	}
}

func TestStuckHolder_AFailedSendGivesTheClaimBackForTheNextPass(t *testing.T) {
	w := newStuckWorld(deleteNowStuck())
	w.mail.sendErr = errors.New("smtp down")
	w.svc.RunDue(context.Background())
	if len(w.stuck.released) != 1 || w.stuck.released[0] != testUser {
		t.Fatalf("released %v, want the claim given back", w.stuck.released)
	}
	if countAction(w.audit.actions, AuditStuckNotified) != 0 {
		t.Fatalf("audit %v: a mail that was not sent must not be recorded as sent", w.audit.actions)
	}
}

func TestStuckHolder_NoMailIsClaimedWhenMailCannotBeSent(t *testing.T) {
	w := newStuckWorld(deleteNowStuck())
	w.mail.canMail = false
	w.svc.RunDue(context.Background())
	if len(w.stuck.claimed) != 0 || len(w.mail.sent) != 0 {
		t.Fatalf("claimed %v, sent %v: with no outgoing mail the notice must stay owed", w.stuck.claimed, w.mail.sent)
	}
}

func TestStuckHolder_ANormalDeletionIsNotMailed(t *testing.T) {
	scheduled := deleteNowStuck()
	scheduled.DeleteNow = false
	w := newStuckWorld(scheduled)
	w.svc.RunDue(context.Background())
	if len(w.stuck.claimed) != 0 || len(w.mail.sent) != 0 {
		t.Fatalf("a 7-day deletion was mailed: claimed %v sent %v", w.stuck.claimed, w.mail.sent)
	}
	if len(w.alerts.calls) != 1 || len(w.alerts.calls[0]) != 1 {
		t.Fatalf("the admin alert still covers it: %+v", w.alerts.calls)
	}
}

func TestStuckHolder_AClaimThatFailsSendsNothing(t *testing.T) {
	w := newStuckWorld(deleteNowStuck())
	w.stuck.claimErr = errors.New("db down")
	w.svc.RunDue(context.Background())
	if len(w.mail.sent) != 0 || len(w.stuck.released) != 0 {
		t.Fatalf("sent %v released %v on a failed claim", w.mail.sent, w.stuck.released)
	}
}

func TestStuckHolder_ASharedOrgIsNamedAsAnOrg(t *testing.T) {
	stuck := deleteNowStuck()
	stuck.Blockers = []Blocker{{Kind: BlockerSharedOrg, OrgID: "org-1", OrgName: "Team Orange"}}
	w := newStuckWorld(stuck)
	w.svc.RunDue(context.Background())
	if len(w.mail.sent) != 1 || len(w.mail.sent[0].Orgs) != 1 || w.mail.sent[0].Orgs[0] != "Team Orange" || len(w.mail.sent[0].Projects) != 0 {
		t.Fatalf("mails %+v, want the org named and no project", w.mail.sent)
	}
}

func TestStuckPhase_FollowsTheDaysSinceTheRequest(t *testing.T) {
	cases := []struct {
		age      time.Duration
		phase    Phase
		daysLeft int
	}{
		{25 * time.Hour, PhaseStuck, 19},
		{18*24*time.Hour - time.Second, PhaseStuck, 3},
		{18 * 24 * time.Hour, PhaseDeadlineNear, 2},
		{19*24*time.Hour + time.Hour, PhaseDeadlineNear, 1},
		{20*24*time.Hour - time.Second, PhaseDeadlineNear, 1},
		{20 * 24 * time.Hour, PhaseDeadlinePassed, 0},
		{25 * 24 * time.Hour, PhaseDeadlinePassed, 0},
	}
	for _, c := range cases {
		stuck := Stuck{Age: c.age}
		if got := stuck.Phase(); got != c.phase {
			t.Errorf("age %v: phase %v, want %v", c.age, got, c.phase)
		}
		if got := stuck.DaysLeft(); got != c.daysLeft {
			t.Errorf("age %v: %d days left, want %d", c.age, got, c.daysLeft)
		}
	}
}

func TestBlockerReason_SaysWhyInThePlatformsWords(t *testing.T) {
	cases := map[string]Blocker{
		"removal failed: boom":                      {Kind: BlockerProject, Status: "DELETING", Failure: "boom"},
		"the org has other members now":             {Kind: BlockerSharedOrg},
		"marked deleted, but apps or sites":         {Kind: BlockerContainer, Status: "DELETED"},
		"its teardown is running or stopped":        {Kind: BlockerProject, Status: "DELETING"},
		"waiting for its backups to be purged":      {Kind: BlockerProject, Status: "BACKUPS_PENDING_DELETE"},
		"still inside its deletion grace period":    {Kind: BlockerProject, Status: "PENDING_DELETION"},
		"not scheduled for removal (status ACTIVE)": {Kind: BlockerProject, Status: "ACTIVE"},
	}
	for want, blocker := range cases {
		if got := blocker.Reason(); !strings.Contains(got, want) {
			t.Errorf("%+v: reason %q, want it to say %q", blocker, got, want)
		}
	}
	long := Blocker{Kind: BlockerProject, Failure: strings.Repeat("x", 1000)}
	if got := long.Reason(); len([]rune(got)) > 400 {
		t.Errorf("a failure text of 1000 characters came through as %d", len([]rune(got)))
	}
}

func countAction(actions []string, want string) int {
	n := 0
	for _, a := range actions {
		if a == want {
			n++
		}
	}
	return n
}

func TestStuckHolder_AClaimWithNoAddressSendsNothing(t *testing.T) {
	w := newStuckWorld(deleteNowStuck())
	w.stuck.address = ""
	w.svc.RunDue(context.Background())
	if len(w.mail.sent) != 0 || len(w.stuck.released) != 0 {
		t.Fatalf("sent %v released %v: with no address there is nothing to send and nothing to give back", w.mail.sent, w.stuck.released)
	}
}

func TestStuckLabels_NameTheProjectOrTheOrgForAnAlert(t *testing.T) {
	if got := projectBlocker.Label(); got != "project Shop (prj-a) of org Mine" {
		t.Errorf("label %q", got)
	}
	unnamed := Blocker{Kind: BlockerContainer, ProjectID: "prj-b", OrgName: "Mine"}
	if got := unnamed.Label(); got != "project prj-b (prj-b) of org Mine" {
		t.Errorf("label %q, want the id when the project has no name", got)
	}
	if got := (Blocker{Kind: BlockerSharedOrg, OrgID: "org-1", OrgName: "Team"}).Label(); got != "org Team (org-1)" {
		t.Errorf("label %q", got)
	}
	if got := (Stuck{}).BlockerLabels(); !strings.Contains(got, "nothing the platform can name") {
		t.Errorf("labels %q", got)
	}
	s := Stuck{Blockers: []Blocker{projectBlocker, {Kind: BlockerSharedOrg, OrgID: "org-1", OrgName: "Team"}}}
	if got := s.BlockerLabels(); !strings.Contains(got, "project Shop (prj-a) of org Mine: removal failed: namespace stuck terminating; org Team (org-1): the org has other members now") {
		t.Errorf("labels %q", got)
	}
}
