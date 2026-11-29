//go:build integration

package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/creditnotice"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
)

// member adds a person to an org with a role; verified false leaves the address unconfirmed.
func member(t *testing.T, store *Store, org, id, role string, verified bool) string {
	t.Helper()
	ctx := context.Background()
	if err := store.CreateUser(ctx, userNamed(id, id)); err != nil {
		t.Fatalf("seed user %s: %v", id, err)
	}
	if verified {
		if err := store.MarkEmailVerified(ctx, id, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: org, UserID: id, Role: role}); err != nil {
		t.Fatalf("add %s: %v", id, err)
	}
	return id + "@x.example.com"
}

func sorted(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return out
}

func TestAudienceIsTheVerifiedActiveOwnersAndAdminsOfThatOrgOnly(t *testing.T) {
	store, org := zeroStore(t, "na")
	other := creditPerson(t, store, "nb")
	ctx := context.Background()
	owner := "na@x.example.com" // verified by creditPerson
	admin := member(t, store, org, "na-admin", domain.OrgRoleAdmin, true)
	member(t, store, org, "na-admin-unverified", domain.OrgRoleAdmin, false)
	member(t, store, org, "na-dev", domain.OrgRoleDeveloper, true)
	member(t, store, org, "na-viewer", domain.OrgRoleViewer, true)
	member(t, store, org, "na-admin-off", domain.OrgRoleAdmin, true)
	if _, err := store.db.Exec(`UPDATE users SET active = false WHERE id = 'na-admin-off'`); err != nil {
		t.Fatal(err)
	}
	member(t, store, other, "nb-admin", domain.OrgRoleAdmin, true)

	audience, err := NewCreditNoticeStore(store).Audience(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sorted(audience.Recipients), sorted([]string{owner, admin}); !slices.Equal(got, want) {
		t.Fatalf("recipients %v, want only the verified, active owner and admin %v", got, want)
	}
	if audience.OrgName != org {
		t.Fatalf("org name %q", audience.OrgName)
	}
	for _, r := range audience.Recipients {
		if strings.Contains(r, "nb") {
			t.Fatalf("another org's person is a recipient: %s", r)
		}
	}
}

func notice(org string, event creditnotice.Event, since time.Time) creditnotice.Notice {
	return creditnotice.Notice{OrgID: org, Event: event, GraceStart: since, Details: creditnotice.Details{OrgName: "Acme", PauseAt: since.Add(7 * 24 * time.Hour), Services: []creditnotice.ServiceRef{{Kind: "app", Name: "api"}}}}
}

func TestAnEventIsRecordedOncePerOrgEventAndGraceStartWithItsRecipientsFixed(t *testing.T) {
	store, org := zeroStore(t, "nc")
	notices := NewCreditNoticeStore(store)
	ctx := context.Background()
	since := databaseNow(t, store).Add(-time.Hour).Truncate(time.Microsecond)

	created, err := notices.Create(ctx, notice(org, creditnotice.EventGraceStarted, since), []string{"a@x.test", "b@x.test"})
	if err != nil || !created {
		t.Fatalf("first create: %v %v", created, err)
	}
	again, err := NewCreditNoticeStore(store).Create(ctx, notice(org, creditnotice.EventGraceStarted, since), []string{"a@x.test", "b@x.test", "late@x.test"})
	if err != nil || again {
		t.Fatalf("the same event is not recorded twice (a restart): %v %v", again, err)
	}
	next, err := notices.Create(ctx, notice(org, creditnotice.EventGraceStarted, since.Add(24*time.Hour)), []string{"a@x.test"})
	if err != nil || !next {
		t.Fatalf("a later grace period is its own: %v %v", next, err)
	}
	due, err := notices.ClaimDue(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 3 {
		t.Fatalf("three deliveries (two, then one; the late address was never added): %d", len(due))
	}
	got, err := notices.Notices(ctx, org, since)
	if err != nil || len(got) != 1 || got[creditnotice.EventGraceStarted].Details.Services[0].Name != "api" {
		t.Fatalf("the sent log reads back with its details: %+v %v", got, err)
	}
}

func TestACrashedSendIsNeverSentAgainAndAFailedOneWaitsOutItsBackoff(t *testing.T) {
	store, org := zeroStore(t, "nd")
	ctx := context.Background()
	since := databaseNow(t, store).Add(-time.Hour).Truncate(time.Microsecond)
	notices := NewCreditNoticeStore(store)
	if _, err := notices.Create(ctx, notice(org, creditnotice.EventGraceStarted, since), []string{"crash@x.test", "fail@x.test"}); err != nil {
		t.Fatal(err)
	}
	due, err := notices.ClaimDue(ctx, 10)
	if err != nil || len(due) != 2 {
		t.Fatalf("claim: %v %v", due, err)
	}
	for _, d := range due {
		if d.Attempts != 1 {
			t.Fatalf("attempt counted at claim: %+v", d)
		}
		if d.Recipient == "fail@x.test" {
			if err := notices.Retry(ctx, d, databaseNow(t, store).Add(time.Hour), "provider down"); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The process dies here: crash@ was claimed and has no outcome. A new process starts.
	restarted := NewCreditNoticeStore(store)
	if again, _ := restarted.ClaimDue(ctx, 10); len(again) != 0 {
		t.Fatalf("a claimed send and a delivery in backoff are not due: %v", again)
	}
	if lost, err := restarted.AbandonUnknown(ctx, time.Hour); err != nil || lost != 0 {
		t.Fatalf("a send claimed a moment ago is not yet called lost: %d %v", lost, err)
	}
	if _, err := store.db.Exec(`UPDATE credit_notice_deliveries SET updated_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	if lost, err := restarted.AbandonUnknown(ctx, time.Hour); err != nil || lost != 1 {
		t.Fatalf("the crashed send is given up, not retried: %d %v", lost, err)
	}
	if again, _ := restarted.ClaimDue(ctx, 10); len(again) != 0 {
		t.Fatalf("never sent again: %v", again)
	}
	for _, d := range due {
		if d.Recipient == "crash@x.test" {
			if err := restarted.Sent(ctx, d); err != nil { // the dead process's outcome arriving late
				t.Fatal(err)
			}
		}
	}
	var status string
	if err := store.db.QueryRow(`SELECT status FROM credit_notice_deliveries WHERE recipient = 'crash@x.test'`).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("a late outcome does not revive a given-up send: %q %v", status, err)
	}
	if _, err := store.db.Exec(`UPDATE credit_notice_deliveries SET next_attempt_at = now() - interval '1 second' WHERE recipient = 'fail@x.test'`); err != nil {
		t.Fatal(err)
	}
	retry, _ := restarted.ClaimDue(ctx, 10)
	if len(retry) != 1 || retry[0].Recipient != "fail@x.test" || retry[0].Attempts != 2 {
		t.Fatalf("the failed one is due once its backoff passed, as attempt 2: %+v", retry)
	}
}

func TestGraceOnIsTrueOnlyForTheGraceThatIsStillRunning(t *testing.T) {
	store, org := zeroStore(t, "ne")
	zero := NewCreditZeroStore(store)
	ctx := context.Background()
	if err := zero.MarkZero(ctx, org); err != nil {
		t.Fatal(err)
	}
	state, err := zero.Org(ctx, org)
	if err != nil || state.Since == nil {
		t.Fatalf("%+v %v", state, err)
	}
	notices := NewCreditNoticeStore(store)
	if on, err := notices.GraceOn(ctx, org, *state.Since); err != nil || !on {
		t.Fatalf("running: %v %v", on, err)
	}
	if on, _ := notices.GraceOn(ctx, org, state.Since.Add(-time.Hour)); on {
		t.Fatal("another grace period's date is not this one")
	}
	if err := zero.ClearZero(ctx, org); err != nil {
		t.Fatal(err)
	}
	if on, _ := notices.GraceOn(ctx, org, *state.Since); on {
		t.Fatal("ended")
	}
}

func TestOpenPausesListsPausedEventsWithNoResumedEventAndPurgeDropsDeletedOrgs(t *testing.T) {
	store, org := zeroStore(t, "nf")
	notices := NewCreditNoticeStore(store)
	ctx := context.Background()
	since := databaseNow(t, store).Add(-time.Hour).Truncate(time.Microsecond)
	for _, event := range []creditnotice.Event{creditnotice.EventPaused} {
		if _, err := notices.Create(ctx, notice(org, event, since), nil); err != nil {
			t.Fatal(err)
		}
	}
	if open, err := notices.OpenPauses(ctx); err != nil || len(open) != 1 || !open[0].GraceStart.Equal(since) {
		t.Fatalf("%v %v", open, err)
	}
	if _, err := notices.Create(ctx, notice(org, creditnotice.EventResumed, since), nil); err != nil {
		t.Fatal(err)
	}
	if open, _ := notices.OpenPauses(ctx); len(open) != 0 {
		t.Fatalf("resumed: %v", open)
	}
	if _, err := notices.Create(ctx, notice("org-gone", creditnotice.EventPaused, since), []string{"g@x.test"}); err != nil {
		t.Fatal(err)
	}
	if err := notices.PurgeOrphans(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := store.db.QueryRow(`SELECT (SELECT count(*) FROM credit_notice_events WHERE org_id = 'org-gone') + (SELECT count(*) FROM credit_notice_deliveries WHERE org_id = 'org-gone')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows of a deleted org are dropped: %d %v", left, err)
	}
	if got, _ := notices.Notices(ctx, org, since); len(got) != 2 {
		t.Fatal("a live org's rows stay")
	}
}

// outbox records mails and fails for as long as failing is set.
type outbox struct {
	mu      sync.Mutex
	sent    []email.Message
	failing bool
}

func (o *outbox) Send(_ context.Context, msg email.Message) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.failing {
		return "", errors.New("provider down")
	}
	o.sent = append(o.sent, msg)
	return "id", nil
}

func (o *outbox) to(subject string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []string
	for _, m := range o.sent {
		if strings.Contains(m.Subject, subject) {
			out = append(out, m.To...)
		}
	}
	return sorted(out)
}

func noticeNotifier(store *Store, sender email.Sender) *creditnotice.Notifier {
	gate := zeroGate()
	allowance := func(tier string) (int64, int64, bool) {
		size, ok := gate.Allowance(tier)
		return size.CPUMilli, size.MemoryBytes, ok
	}
	return creditnotice.New(NewCreditZeroStore(store), NewCreditNoticeStore(store), sender, allowance, 7*24*time.Hour,
		creditnotice.MailConfig{From: "noreply@x.test", SupportEmail: "help@x.test", StudioURL: "https://studio.test"})
}

// The whole path through the real stores: the grace starts, the mail goes once to the right people, the
// grace ends and the enforcer pauses while the provider is down, then credit returns and one resumed mail.
func TestEndToEndAFailingMailerNeverStopsAPauseAndEveryMailGoesOnce(t *testing.T) {
	store, org := zeroStore(t, "ng")
	fund(t, store, org, 5)
	owner := "ng@x.example.com"
	admin := member(t, store, org, "ng-admin", domain.OrgRoleAdmin, true)
	member(t, store, org, "ng-dev", domain.OrgRoleDeveloper, true)
	member(t, store, org, "ng-unverified", domain.OrgRoleAdmin, false)
	other := creditPerson(t, store, "nh")
	member(t, store, other, "nh-admin", domain.OrgRoleAdmin, true)
	newDatabase(t, store, "proj-ng", org)
	addApp(t, store, "proj-ng", "app-big", "ACTIVE", 4, time.Hour)
	drain(t, store, org)
	ctx := context.Background()

	work := &pauseApplying{store: store}
	enforcer := zeroEnforcer(store, work, zeroGate())
	box := &outbox{}
	notifier := noticeNotifier(store, box)
	both := func() {
		t.Helper()
		if err := enforcer.Pass(ctx); err != nil {
			t.Fatalf("enforcer: %v", err)
		}
		if err := notifier.Pass(ctx); err != nil {
			t.Fatalf("notifier: %v", err)
		}
	}

	both()
	both()
	both()
	if got := box.to("will pause"); !slices.Equal(got, sorted([]string{owner, admin})) {
		t.Fatalf("the grace start mail goes once to the verified owner and admin of this org only: %v", got)
	}
	for _, m := range box.sent {
		if strings.Contains(m.TextBody, "nh") || !strings.Contains(m.TextBody, "app-big") {
			t.Fatalf("a mail names this org's services and nobody else's:\n%s", m.TextBody)
		}
	}

	box.failing = true
	if _, err := store.db.Exec(`UPDATE credit_zero_orgs SET since = now() - interval '7 days 1 minute' WHERE org_id = $1`, org); err != nil {
		t.Fatal(err)
	}
	both()
	if len(work.calls) == 0 {
		t.Fatal("the pause happened although every mail failed")
	}
	if got := box.to("were paused"); len(got) != 0 {
		t.Fatalf("nothing could be sent: %v", got)
	}
	if _, err := store.db.Exec(`UPDATE credit_notice_deliveries SET next_attempt_at = now() - interval '1 second' WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	box.failing = false
	both()
	both()
	if got := box.to("were paused"); !slices.Equal(got, sorted([]string{owner, admin})) {
		t.Fatalf("the paused mail went once each after the retry: %v", got)
	}
	if got := box.to("will pause"); len(got) != 2 {
		t.Fatalf("the warning is not sent again: %v", got)
	}

	fund(t, store, org, 5)
	both()
	both()
	both()
	if got := box.to("running again"); !slices.Equal(got, sorted([]string{owner, admin})) {
		t.Fatalf("one resumed mail each: %v", got)
	}
	var stuck int
	if err := store.db.QueryRow(`SELECT count(*) FROM credit_notice_deliveries WHERE status IN ('pending', 'sending')`).Scan(&stuck); err != nil || stuck != 0 {
		t.Fatalf("nothing is left waiting: %d %v", stuck, err)
	}
}
