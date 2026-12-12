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
	"github.com/excalibase/provisioning-poc/internal/storage"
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
	if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: org, UserID: id, Role: role, AddedBy: id}); err != nil {
		t.Fatalf("add %s: %v", id, err)
	}
	return id + "@x.example.com"
}

// warnedLongAgo gives every org in a grace period a recorded warning eight days old, as if the
// notifier had run all along; the enforcer pauses only a full grace after such a row.
func warnedLongAgo(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.seed().Exec(`
		INSERT INTO credit_notice_events (org_id, event, grace_start, created_at)
		SELECT org_id, 'grace_started', since, now() - interval '8 days' FROM credit_zero_orgs
		ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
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
	if _, err := store.seed().Exec(`UPDATE users SET active = false WHERE id = 'na-admin-off'`); err != nil {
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
	due := claimAll(t, notices)
	if len(due) != 3 {
		t.Fatalf("three deliveries (two, then one; the late address was never added): %d", len(due))
	}
	got, err := notices.Notices(ctx, org, since)
	if err != nil || len(got) != 1 || got[creditnotice.EventGraceStarted].Details.Services[0].Name != "api" {
		t.Fatalf("the sent log reads back with its details: %+v %v", got, err)
	}
}

func claimAll(t *testing.T, notices *CreditNoticeStore) []creditnotice.Delivery {
	t.Helper()
	var claimed []creditnotice.Delivery
	for {
		d, ok, err := notices.ClaimNext(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return claimed
		}
		claimed = append(claimed, d)
	}
}

func ageDeliveries(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.seed().Exec(`UPDATE credit_notice_deliveries SET updated_at = now() - interval '2 hours' WHERE status = 'sending'`); err != nil {
		t.Fatal(err)
	}
}

func deliveryStatus(t *testing.T, store *Store, recipient string) string {
	t.Helper()
	var status string
	if err := store.db.QueryRow(`SELECT status FROM credit_notice_deliveries WHERE recipient = $1`, recipient).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

// expectAbandoned says how many unknown sends went back to the queue and how many were given up.
func expectAbandoned(t *testing.T, notices *CreditNoticeStore, requeued, lost int, why string) {
	t.Helper()
	gotRequeued, gotLost, err := notices.AbandonUnknown(context.Background(), time.Hour)
	if err != nil || gotRequeued != requeued || gotLost != lost {
		t.Fatalf("%s: %d %d %v", why, gotRequeued, gotLost, err)
	}
}

func TestAWarningThatCrashedMidSendIsSentOnceMoreAndAPausedMailIsNeverSentAgain(t *testing.T) {
	store, org := zeroStore(t, "nd")
	ctx := context.Background()
	since := databaseNow(t, store).Add(-time.Hour).Truncate(time.Microsecond)
	notices := NewCreditNoticeStore(store)
	if _, err := notices.Create(ctx, notice(org, creditnotice.EventGraceStarted, since), []string{"warn@x.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := notices.Create(ctx, notice(org, creditnotice.EventPaused, since), []string{"paused@x.test"}); err != nil {
		t.Fatal(err)
	}
	if got := claimAll(t, notices); len(got) != 2 || got[0].Attempts != 1 {
		t.Fatalf("claim: %v", got)
	}
	// The process dies here: both were claimed and neither has an outcome. A new process starts.
	restarted := NewCreditNoticeStore(store)
	if again, _, _ := restarted.ClaimNext(ctx); again.Recipient != "" {
		t.Fatalf("a claimed send is not due: %v", again)
	}
	expectAbandoned(t, restarted, 0, 0, "a send claimed a moment ago is not yet called lost")
	ageDeliveries(t, store)
	expectAbandoned(t, restarted, 1, 1, "the warning goes back once, the paused mail is given up")
	again := claimAll(t, restarted)
	if len(again) != 1 || again[0].Recipient != "warn@x.test" || again[0].Attempts != 2 {
		t.Fatalf("only the warning is sent again, as attempt 2: %+v", again)
	}
	// It crashes a second time: it is not put back twice.
	ageDeliveries(t, store)
	expectAbandoned(t, restarted, 0, 1, "a second crash gives it up")
	if rest := claimAll(t, restarted); len(rest) != 0 {
		t.Fatalf("never sent again: %v", rest)
	}
	if err := restarted.Sent(ctx, again[0]); err != nil { // the dead process's outcome arriving late
		t.Fatal(err)
	}
	if got := deliveryStatus(t, store, "warn@x.test"); got != "sent" {
		t.Fatalf("a mail that did go is recorded as sent even after it was given up: %q", got)
	}
}

func TestAFailedDeliveryWaitsOutItsBackoffAndIsNotClaimedTwice(t *testing.T) {
	store, org := zeroStore(t, "ni")
	ctx := context.Background()
	since := databaseNow(t, store).Add(-time.Hour).Truncate(time.Microsecond)
	notices := NewCreditNoticeStore(store)
	if _, err := notices.Create(ctx, notice(org, creditnotice.EventGraceStarted, since), []string{"fail@x.test"}); err != nil {
		t.Fatal(err)
	}
	got := claimAll(t, notices)
	if len(got) != 1 {
		t.Fatalf("%v", got)
	}
	if err := notices.Retry(ctx, got[0], databaseNow(t, store).Add(time.Hour), "provider down"); err != nil {
		t.Fatal(err)
	}
	if again := claimAll(t, notices); len(again) != 0 {
		t.Fatalf("not due in backoff: %v", again)
	}
	if _, err := store.seed().Exec(`UPDATE credit_notice_deliveries SET next_attempt_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if retry := claimAll(t, notices); len(retry) != 1 || retry[0].Attempts != 2 {
		t.Fatalf("due again as attempt 2: %+v", retry)
	}
}

func TestCanReceiveIsTrueOnlyWhileThePersonIsAVerifiedActiveOwnerOrAdminOfThatOrg(t *testing.T) {
	store, org := zeroStore(t, "nj")
	other := creditPerson(t, store, "nk")
	notices := NewCreditNoticeStore(store)
	ctx := context.Background()
	admin := member(t, store, org, "nj-admin", domain.OrgRoleAdmin, true)
	dev := member(t, store, org, "nj-dev", domain.OrgRoleDeveloper, true)
	unverified := member(t, store, org, "nj-unv", domain.OrgRoleAdmin, false)
	check := func(who, orgID string, want bool) {
		t.Helper()
		if got, err := notices.CanReceive(ctx, orgID, who); err != nil || got != want {
			t.Fatalf("%s in %s: %v %v, want %v", who, orgID, got, err, want)
		}
	}
	check("nj@x.example.com", org, true)
	check(admin, org, true)
	check(dev, org, false)
	check(unverified, org, false)
	check(admin, other, false)
	if err := store.UpdateOrgMemberRole(ctx, storage.MemberChange{OrgID: org, ActorID: "nj-admin", UserID: "nj-admin"}, domain.OrgRoleDeveloper); err != nil {
		t.Fatal(err)
	}
	check(admin, org, false)
}

func TestAnEventRecordedWithNobodyToTellGetsItsDeliveriesLater(t *testing.T) {
	store, org := zeroStore(t, "nl")
	notices := NewCreditNoticeStore(store)
	ctx := context.Background()
	since := databaseNow(t, store).Add(-time.Hour).Truncate(time.Microsecond)
	if _, err := notices.Create(ctx, notice(org, creditnotice.EventGraceStarted, since), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := notices.Create(ctx, notice(org, creditnotice.EventPaused, since), []string{"a@x.test"}); err != nil {
		t.Fatal(err)
	}
	empty, err := notices.EmptyNotices(ctx)
	if err != nil || len(empty) != 1 || empty[0].Event != creditnotice.EventGraceStarted || empty[0].Details.Services[0].Name != "api" {
		t.Fatalf("only the event nobody was told of: %+v %v", empty, err)
	}
	if err := notices.AddRecipients(ctx, empty[0], []string{"late@x.test", "late@x.test"}); err != nil {
		t.Fatal(err)
	}
	if again, _ := notices.EmptyNotices(ctx); len(again) != 0 {
		t.Fatalf("filled: %+v", again)
	}
	if got := claimAll(t, notices); len(got) != 2 {
		t.Fatalf("the late address and the other one: %v", got)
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
	if _, err := store.seed().Exec(`UPDATE credit_zero_orgs SET since = now() - interval '7 days 1 minute' WHERE org_id = $1`, org); err != nil {
		t.Fatal(err)
	}
	warnedLongAgo(t, store)
	both()
	if len(work.calls) == 0 {
		t.Fatal("the pause happened although every mail failed")
	}
	if got := box.to("were paused"); len(got) != 0 {
		t.Fatalf("nothing could be sent: %v", got)
	}
	if _, err := store.seed().Exec(`UPDATE credit_notice_deliveries SET next_attempt_at = now() - interval '1 second' WHERE status = 'pending'`); err != nil {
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

// An owner suspended through the whole grace, or a notifier that was down for it, must not meet a pause
// with no warning: the enforcer waits for the recorded warning and a full grace after it.
func TestEndToEndNothingPausesWithoutARecordedWarningAndAFullGraceAfterIt(t *testing.T) {
	store, org := zeroStore(t, "nm")
	fund(t, store, org, 5)
	newDatabase(t, store, "proj-nm", org)
	addApp(t, store, "proj-nm", "app-big", "ACTIVE", 4, time.Hour)
	drain(t, store, org)
	ctx := context.Background()
	work := &pauseApplying{store: store}
	enforcer := zeroEnforcer(store, work, zeroGate())
	box := &outbox{}
	notifier := noticeNotifier(store, box)

	if err := enforcer.Pass(ctx); err != nil { // marks the grace
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`UPDATE credit_zero_orgs SET since = now() - interval '30 days' WHERE org_id = $1`, org); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`INSERT INTO abuse_suspensions (user_id) VALUES ('nm')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := errors.Join(enforcer.Pass(ctx), notifier.Pass(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	if len(work.calls) != 0 || len(box.sent) != 0 {
		t.Fatalf("a suspended owner is neither paused nor mailed: %v %d", work.calls, len(box.sent))
	}
	if _, err := store.seed().Exec(`DELETE FROM abuse_suspensions WHERE user_id = 'nm'`); err != nil {
		t.Fatal(err)
	}
	if err := enforcer.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(work.calls) != 0 {
		t.Fatalf("unsuspended, the grace is long over but no warning exists: nothing may pause: %v", work.calls)
	}
	if err := notifier.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := box.to("will pause"); len(got) != 1 {
		t.Fatalf("the warning goes out the minute it can: %v", got)
	}
	if err := enforcer.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(work.calls) != 0 {
		t.Fatalf("a recorded warning alone is not enough: a full grace must follow it: %v", work.calls)
	}
	if _, err := store.seed().Exec(`UPDATE credit_notice_events SET created_at = now() - interval '7 days 1 minute'`); err != nil {
		t.Fatal(err)
	}
	if err := enforcer.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(work.calls) == 0 {
		t.Fatal("a grace after the recorded warning, the pause happens")
	}
}

func TestANewDeliveryIsPendingAndTheDueIndexIsPartial(t *testing.T) {
	store, org := zeroStore(t, "np")
	notices := NewCreditNoticeStore(store)
	ctx := context.Background()
	since := databaseNow(t, store).Add(-time.Hour).Truncate(time.Microsecond)
	if _, err := notices.Create(ctx, notice(org, creditnotice.EventGraceStarted, since), []string{"a@x.test"}); err != nil {
		t.Fatal(err)
	}
	if err := notices.AddRecipients(ctx, notice(org, creditnotice.EventGraceStarted, since), []string{"b@x.test"}); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"a@x.test", "b@x.test"} {
		if got := deliveryStatus(t, store, who); got != "pending" {
			t.Fatalf("%s: a new delivery is %q", who, got)
		}
	}
	var definition string
	if err := store.db.QueryRow(`SELECT indexdef FROM pg_indexes WHERE indexname = 'idx_credit_notice_deliveries_due'`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(definition, "WHERE (status = 'pending'") {
		t.Fatalf("the claim query scans only pending rows: %s", definition)
	}
}
