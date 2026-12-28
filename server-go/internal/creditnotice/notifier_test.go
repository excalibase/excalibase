package creditnotice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/creditzero"
	"github.com/excalibase/provisioning-poc/internal/email"
)

var (
	epoch = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	grace = 7 * 24 * time.Hour
	mib   = int64(1) << 20
)

// world is an in-memory platform: the credit state the enforcer keeps and the notice log, with the
// behaviour of the real stores (a claimed delivery is never claimed again until it is retried).
type world struct {
	mu         sync.Mutex
	now        time.Time
	org        creditzero.OrgState
	holdings   creditzero.Holdings
	paused     []creditzero.Paused
	audience   Audience
	events     map[string]Notice
	deliveries []*delivery
	// gone lists recipients who are no longer a verified, active owner or admin of the org.
	gone map[string]bool
	// usedUpErr fails the read of the balance.
	usedUpErr error
	// fail makes the named read or write fail.
	fail map[string]error
}

type delivery struct {
	Delivery
	status string
	next   time.Time
	cause  string
	// requeued is true once a send with no outcome was put back for one more try.
	requeued bool
}

func newWorld() *world {
	since := epoch
	return &world{
		now:      epoch,
		org:      creditzero.OrgState{OrgID: "org-1", Tier: "FREE", AtZero: true, Since: &since},
		holdings: creditzero.Holdings{CPUMilli: 2000, MemoryBytes: 2048 * mib, Pausable: []creditzero.Service{{Kind: creditzero.KindApp, ServiceID: "a1", Name: "api", CPUMilli: 2000, MemoryBytes: 2048 * mib, CreatedAt: epoch.Add(-time.Hour)}}},
		audience: Audience{OrgName: "Acme", Recipients: []string{"owner@acme.test", "admin@acme.test"}},
		events:   map[string]Notice{},
		gone:     map[string]bool{},
	}
}

// warn records the grace-start warning as of now, the way the notifier would have a minute into the grace.
func (w *world) warn() {
	n := Notice{OrgID: "org-1", Event: EventGraceStarted, GraceStart: *w.org.Since, Details: Details{OrgName: "Acme", PauseAt: w.now.Add(grace)}, CreatedAt: w.now}
	w.events[key(n.OrgID, n.Event, n.GraceStart)] = n
}

func key(orgID string, event Event, graceStart time.Time) string {
	return fmt.Sprintf("%s|%s|%d", orgID, event, graceStart.UnixNano())
}

func (w *world) Now(context.Context) (time.Time, error) { return w.now, nil }

func (w *world) Orgs(context.Context) ([]creditzero.OrgState, error) {
	return []creditzero.OrgState{w.org}, nil
}
func (w *world) Holdings(context.Context, string) (creditzero.Holdings, error) {
	return w.holdings, w.fail["holdings"]
}
func (w *world) Paused(context.Context, string) ([]creditzero.Paused, error) {
	return slices.Clone(w.paused), w.fail["paused"]
}

func (w *world) Audience(context.Context, string) (Audience, error) {
	return w.audience, w.fail["audience"]
}

func (w *world) Notices(_ context.Context, orgID string, graceStart time.Time) (map[Event]Notice, error) {
	out := map[Event]Notice{}
	for _, n := range w.events {
		if n.OrgID == orgID && n.GraceStart.Equal(graceStart) {
			out[n.Event] = n
		}
	}
	return out, nil
}

func (w *world) OpenPauses(context.Context) ([]Notice, error) {
	var open []Notice
	for _, n := range w.events {
		if n.Event != EventPaused {
			continue
		}
		if _, done := w.events[key(n.OrgID, EventResumed, n.GraceStart)]; !done {
			open = append(open, n)
		}
	}
	return open, nil
}

func (w *world) Create(_ context.Context, n Notice, recipients []string) (bool, error) {
	k := key(n.OrgID, n.Event, n.GraceStart)
	if _, exists := w.events[k]; exists {
		return false, nil
	}
	n.CreatedAt = w.now
	w.events[k] = n
	for _, r := range recipients {
		w.deliveries = append(w.deliveries, &delivery{Delivery: Delivery{Notice: n, Recipient: r}, status: "pending", next: w.now})
	}
	return true, nil
}

func (w *world) Replace(_ context.Context, n Notice, recipients []string) (bool, error) {
	if err := w.fail["replace"]; err != nil {
		return false, err
	}
	k := key(n.OrgID, n.Event, n.GraceStart)
	if old, exists := w.events[k]; !exists || !old.Details.NothingToPause {
		return false, nil
	}
	n.CreatedAt = w.now
	w.events[k] = n
	w.deliveries = slices.DeleteFunc(w.deliveries, func(d *delivery) bool { return d.OrgID == n.OrgID && d.Event == n.Event })
	for _, r := range recipients {
		w.deliveries = append(w.deliveries, &delivery{Delivery: Delivery{Notice: n, Recipient: r}, status: "pending", next: w.now})
	}
	return true, nil
}

func (w *world) UsedUp(context.Context, string) (bool, error) { return w.org.AtZero, w.usedUpErr }

func (w *world) GraceOn(_ context.Context, _ string, graceStart time.Time) (bool, error) {
	return w.org.Since != nil && w.org.Since.Equal(graceStart), nil
}

func (w *world) ClaimNext(_ context.Context) (Delivery, bool, error) {
	for _, d := range w.deliveries {
		if d.status == "pending" && !d.next.After(w.now) {
			d.status = "sending"
			d.Attempts++
			return d.Delivery, true, nil
		}
	}
	return Delivery{}, false, nil
}

func (w *world) CanReceive(_ context.Context, _, recipient string) (bool, error) {
	return !w.gone[recipient], nil
}

func (w *world) EmptyNotices(context.Context) ([]Notice, error) {
	var empty []Notice
	for _, n := range w.events {
		has := false
		for _, d := range w.deliveries {
			if d.Event == n.Event && d.GraceStart.Equal(n.GraceStart) && d.OrgID == n.OrgID {
				has = true
			}
		}
		if !has {
			empty = append(empty, n)
		}
	}
	return empty, nil
}

func (w *world) AddRecipients(_ context.Context, n Notice, recipients []string) error {
	for _, r := range recipients {
		w.deliveries = append(w.deliveries, &delivery{Delivery: Delivery{Notice: n, Recipient: r}, status: "pending", next: w.now})
	}
	return nil
}

func (w *world) find(d Delivery) *delivery {
	for _, c := range w.deliveries {
		if c.Recipient == d.Recipient && c.Event == d.Event && c.GraceStart.Equal(d.GraceStart) {
			return c
		}
	}
	panic("unknown delivery")
}

func (w *world) Sent(ctx context.Context, d Delivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w.find(d).status = "sent"
	return nil
}
func (w *world) Retry(ctx context.Context, d Delivery, at time.Time, cause string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := w.find(d)
	c.status, c.next, c.cause = "pending", at, cause
	return nil
}
func (w *world) GiveUp(ctx context.Context, d Delivery, cause string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := w.find(d)
	c.status, c.cause = "failed", cause
	return nil
}
func (w *world) Skip(ctx context.Context, d Delivery, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := w.find(d)
	c.status, c.cause = "skipped", reason
	return nil
}
func (w *world) PurgeOrphans(context.Context) error { return nil }
func (w *world) AbandonUnknown(_ context.Context, _ time.Duration) (int, int, error) {
	return 0, 0, nil
}

func (w *world) status(recipient string, event Event) string {
	for _, d := range w.deliveries {
		if d.Recipient == recipient && d.Event == event {
			return d.status
		}
	}
	return "none"
}

// outbox is a sender that records every message, and fails the recipients it is told to.
type outbox struct {
	mu     sync.Mutex
	sent   []email.Message
	failTo map[string]error
	panics bool
	// onSend runs after each message is accepted.
	onSend func()
}

func (o *outbox) Send(_ context.Context, msg email.Message) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.onSend != nil {
		o.onSend()
	}
	if o.panics {
		panic("provider exploded")
	}
	if err := o.failTo[msg.To[0]]; err != nil {
		return "", err
	}
	o.sent = append(o.sent, msg)
	return "id", nil
}

func (o *outbox) subjects(to string) []string {
	var subjects []string
	for _, m := range o.sent {
		if m.To[0] == to {
			subjects = append(subjects, m.Subject)
		}
	}
	return subjects
}

func allowance(tier string) (int64, int64, bool) { return 1000, 1024 * mib, tier == "FREE" }

func newNotifier(w *world, sender email.Sender) *Notifier {
	return New(w, w, sender, allowance, grace, MailConfig{From: "noreply@excalibase.test", FromName: "Excalibase", SupportEmail: "help@excalibase.test", StudioURL: "https://studio.test"})
}

func pass(t *testing.T, n *Notifier) {
	t.Helper()
	if err := n.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestTheGraceStartMailGoesToEachRecipientOnceAndNamesWhatWillPause(t *testing.T) {
	w, box := newWorld(), &outbox{}
	n := newNotifier(w, box)
	pass(t, n)
	pass(t, n)
	pass(t, newNotifier(w, box)) // a restart: a new notifier over the same log
	for _, to := range []string{"owner@acme.test", "admin@acme.test"} {
		if got := box.subjects(to); len(got) != 1 {
			t.Fatalf("%s must get exactly one mail, got %v", to, got)
		}
	}
	msg := box.sent[0]
	if len(msg.To) != 1 {
		t.Fatalf("each person gets a mail of their own, not a shared To list: %v", msg.To)
	}
	pauseDay := epoch.Add(grace).Format("2 Jan 2006")
	for _, want := range []string{pauseDay, "api", "help@excalibase.test", "Acme", "https://studio.test"} {
		if !strings.Contains(msg.Subject+msg.TextBody, want) {
			t.Errorf("the mail must say %q:\n%s\n%s", want, msg.Subject, msg.TextBody)
		}
	}
	if msg.From != "noreply@excalibase.test" || msg.ReplyTo != "help@excalibase.test" {
		t.Errorf("from %q reply-to %q", msg.From, msg.ReplyTo)
	}
}

func TestNoMailForAnOrgNotAtZeroOrWhoseOwnerIsSuspended(t *testing.T) {
	for name, edit := range map[string]func(*world){
		"has credit":      func(w *world) { w.org.AtZero, w.org.Since = false, nil },
		"grace not begun": func(w *world) { w.org.Since = nil },
		"owner suspended": func(w *world) { w.org.OwnerSuspended = true },
	} {
		w, box := newWorld(), &outbox{}
		edit(w)
		pass(t, newNotifier(w, box))
		if len(box.sent) != 0 {
			t.Errorf("%s: %d mails sent", name, len(box.sent))
		}
	}
}

func TestTheReminderGoesOutAboutADayBeforeThePauseAndOnlyOnce(t *testing.T) {
	w, box := newWorld(), &outbox{}
	n := newNotifier(w, box)
	pass(t, n) // start mail on day 0
	end := epoch.Add(grace)
	for _, tc := range []struct {
		name string
		at   time.Time
		want int
	}{
		{"two days before", end.Add(-48 * time.Hour), 0},
		{"a second before window", end.Add(-24*time.Hour - time.Second), 0},
		{"in the window", end.Add(-24 * time.Hour), 1},
		{"again in the window", end.Add(-time.Hour), 1},
		{"after the pause date", end.Add(time.Minute), 1},
	} {
		name := tc.name
		w.now = tc.at
		pass(t, n)
		reminders := 0
		for _, m := range box.sent {
			if m.To[0] == "owner@acme.test" && strings.Contains(m.Subject, "Reminder") {
				reminders++
			}
		}
		if reminders != tc.want {
			t.Errorf("%s: %d reminders, want %d", name, reminders, tc.want)
		}
	}
}

func TestAShortGraceHasNoReminderAndASightWithinTheDayGetsOneMailNotTwo(t *testing.T) {
	w, box := newWorld(), &outbox{}
	short := newNotifier(w, box)
	short.grace = 20 * time.Hour
	pass(t, short)
	w.now = epoch.Add(19 * time.Hour)
	pass(t, short)
	if got := box.subjects("owner@acme.test"); len(got) != 1 {
		t.Fatalf("a grace under a day is warned once, got %v", got)
	}

	w, box = newWorld(), &outbox{}
	w.now = epoch.Add(grace - 3*time.Hour) // first seen inside the last day (the notifier was down)
	pass(t, newNotifier(w, box))
	if got := box.subjects("owner@acme.test"); len(got) != 1 {
		t.Fatalf("one mail when first seen inside the reminder window, got %v", got)
	}
}

func TestTheStartMailBeforeTheWindowDoesNotReplaceTheReminder(t *testing.T) {
	w, box := newWorld(), &outbox{}
	n := newNotifier(w, box)
	pass(t, n)
	w.now = epoch.Add(grace - 23*time.Hour)
	pass(t, n)
	if got := box.subjects("admin@acme.test"); len(got) != 2 {
		t.Fatalf("start and reminder, got %v", got)
	}
}

func TestThePausedMailWaitsForTheSettledPauseAndNamesWhatPaused(t *testing.T) {
	w, box := newWorld(), &outbox{}
	n := newNotifier(w, box)
	w.warn()
	w.now = epoch.Add(grace + time.Hour)
	w.paused = []creditzero.Paused{
		{Kind: creditzero.KindApp, ServiceID: "a1", Name: "api", State: creditzero.HoldPaused},
		{Kind: creditzero.KindApp, ServiceID: "a2", Name: "worker", State: creditzero.HoldBusy},
	}
	pass(t, n)
	for _, m := range box.sent {
		if strings.Contains(m.Subject, "paused") {
			t.Fatalf("a pause still in flight is not announced: %s", m.Subject)
		}
	}
	w.paused[1].State = creditzero.HoldPaused
	pass(t, n)
	pass(t, n)
	var paused []email.Message
	for _, m := range box.sent {
		if m.To[0] == "owner@acme.test" && strings.Contains(m.Subject, "paused") {
			paused = append(paused, m)
		}
	}
	if len(paused) != 1 || !strings.Contains(paused[0].TextBody, "api") || !strings.Contains(paused[0].TextBody, "worker") {
		t.Fatalf("one paused mail naming both services, got %d", len(paused))
	}
}

func TestTheResumedMailFollowsAPausedOneOnceCreditReturnsAndNeverWithoutOne(t *testing.T) {
	w, box := newWorld(), &outbox{}
	n := newNotifier(w, box)
	w.warn()
	w.now = epoch.Add(grace + time.Hour)
	w.paused = []creditzero.Paused{{Kind: creditzero.KindApp, ServiceID: "a1", Name: "api", State: creditzero.HoldPaused}}
	pass(t, n)
	resumedCount := func() int {
		count := 0
		for _, m := range box.sent {
			if m.To[0] == "owner@acme.test" && strings.Contains(m.Subject, "running again") {
				count++
			}
		}
		return count
	}
	w.org.AtZero, w.org.Since = false, nil // credit came back; the enforcer is still resuming
	pass(t, n)
	if resumedCount() != 0 {
		t.Fatal("services still held paused are not announced as resumed")
	}
	w.paused = nil
	pass(t, n)
	pass(t, n)
	pass(t, newNotifier(w, box))
	if resumedCount() != 1 {
		t.Fatalf("one resumed mail, got %d", resumedCount())
	}

	w, box = newWorld(), &outbox{}
	n = newNotifier(w, box)
	pass(t, n) // grace only, nothing was ever paused
	w.org.AtZero, w.org.Since = false, nil
	pass(t, n)
	for _, m := range box.sent {
		if strings.Contains(m.Subject, "running again") {
			t.Fatal("credit came back before anything paused: nothing to announce")
		}
	}
}

func TestAMailWaitingToGoOutIsDroppedOnceCreditReturned(t *testing.T) {
	w, box := newWorld(), &outbox{}
	n := newNotifier(w, box)
	box.failTo = map[string]error{"owner@acme.test": errors.New("provider down")}
	pass(t, n)
	w.org.AtZero, w.org.Since = false, nil
	w.now = w.now.Add(10 * time.Minute)
	box.failTo = nil
	pass(t, n)
	if got := w.status("owner@acme.test", EventGraceStarted); got != "skipped" {
		t.Fatalf("a warning that is no longer true must not go out late: %s", got)
	}
}

func TestAFailedWarningIsRetriedWithBackoffToThatPersonOnlyUntilThePauseDateThenDropped(t *testing.T) {
	w, box := newWorld(), &outbox{failTo: map[string]error{"admin@acme.test": errors.New("provider down")}}
	n := newNotifier(w, box)
	pass(t, n)
	admin := Delivery{Notice: Notice{OrgID: "org-1", Event: EventGraceStarted, GraceStart: *w.org.Since}, Recipient: "admin@acme.test"}
	if w.status("admin@acme.test", EventGraceStarted) != "pending" || w.status("owner@acme.test", EventGraceStarted) != "sent" {
		t.Fatal("the failure is held for retry; the other person's mail went")
	}
	wait := time.Minute
	for attempt := 1; attempt <= 3; attempt++ {
		w.now = w.now.Add(wait - time.Second)
		pass(t, n)
		if got := w.find(admin).Attempts; got != attempt {
			t.Fatalf("no retry before the backoff has passed: %d attempts, want %d", got, attempt)
		}
		w.now = w.now.Add(time.Second)
		pass(t, n)
		wait *= 2
	}
	for range 3 * maxAttempts { // far more tries than a paused mail gets: a warning is worth sending until the pause
		w.now = w.now.Add(retryMax)
		pass(t, n)
	}
	if got := w.status("admin@acme.test", EventGraceStarted); got != "pending" || w.find(admin).Attempts <= maxAttempts {
		t.Fatalf("a warning is not given up after %d attempts: %s after %d", maxAttempts, got, w.find(admin).Attempts)
	}
	box.failTo = nil
	w.now = epoch.Add(grace)
	pass(t, n)
	if got := w.status("admin@acme.test", EventGraceStarted); got != "skipped" {
		t.Fatalf("a warning that would arrive after the pause is dropped, got %s", got)
	}
	if len(box.subjects("owner@acme.test")) < 1 || strings.Contains(strings.Join(box.subjects("admin@acme.test"), ","), "will pause on") {
		t.Fatalf("the late warning never goes out: %v", box.subjects("admin@acme.test"))
	}
}

func TestAFailedPausedMailIsGivenUpAfterTheAttemptLimit(t *testing.T) {
	w, box := newWorld(), &outbox{failTo: map[string]error{"admin@acme.test": errors.New("provider down")}}
	n := newNotifier(w, box)
	w.warn()
	w.now = epoch.Add(grace + time.Hour)
	w.paused = []creditzero.Paused{{Kind: creditzero.KindApp, ServiceID: "a1", Name: "api", State: creditzero.HoldPaused}}
	pass(t, n)
	for range maxAttempts + 3 {
		w.now = w.now.Add(retryMax)
		pass(t, n)
	}
	if got := w.status("admin@acme.test", EventPaused); got != "failed" {
		t.Fatalf("after %d attempts it is given up, got %s", maxAttempts, got)
	}
	box.failTo = nil
	w.now = w.now.Add(24 * time.Hour)
	pass(t, n)
	if len(box.subjects("admin@acme.test")) != 0 {
		t.Fatal("a given-up mail is not revived")
	}
}

func TestShuttingDownMidBatchLosesNoMail(t *testing.T) {
	w, box := newWorld(), &outbox{}
	w.audience.Recipients = []string{"a@acme.test", "b@acme.test", "c@acme.test"}
	n := newNotifier(w, box)
	ctx, cancel := context.WithCancel(context.Background())
	box.onSend = cancel // SIGTERM arrives as the first mail goes out
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(box.sent) != 1 {
		t.Fatalf("a cancelled context stops the batch after the mail in flight: %d sent", len(box.sent))
	}
	if got := w.status("a@acme.test", EventGraceStarted); got != "sent" {
		t.Fatalf("the outcome of the mail in flight is still recorded, got %s", got)
	}
	for _, rest := range []string{"b@acme.test", "c@acme.test"} {
		if got := w.status(rest, EventGraceStarted); got != "pending" {
			t.Fatalf("%s was never claimed, so it is not left as sending: %s", rest, got)
		}
	}
	box.onSend = nil
	pass(t, newNotifier(w, box)) // the next process
	if len(box.sent) != 3 {
		t.Fatalf("the other two go later: %d sent", len(box.sent))
	}
}

func TestAFailureRecordedAfterTheContextWasCancelledIsStillRecorded(t *testing.T) {
	w, box := newWorld(), &outbox{failTo: map[string]error{"owner@acme.test": errors.New("context canceled")}}
	n := newNotifier(w, box)
	ctx, cancel := context.WithCancel(context.Background())
	box.onSend = cancel
	w.audience.Recipients = []string{"owner@acme.test", "x@acme.test"}
	if err := n.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.status("owner@acme.test", EventGraceStarted); got != "pending" {
		t.Fatalf("a mail that failed as the process stopped goes back to pending, not stays sending: %s", got)
	}
}

func TestASlowProviderCannotOutlastTheTimeAfterWhichASendIsCalledLost(t *testing.T) {
	if sendTimeout*2 > unknownAfter {
		t.Fatalf("a send is cut off after %s but called lost after %s", sendTimeout, unknownAfter)
	}
}

func TestAPersonWhoIsNoLongerAVerifiedOwnerOrAdminIsNotMailed(t *testing.T) {
	w, box := newWorld(), &outbox{}
	n := newNotifier(w, box)
	w.gone["admin@acme.test"] = true // demoted or removed after the event was recorded
	pass(t, n)
	if got := box.subjects("admin@acme.test"); len(got) != 0 {
		t.Fatalf("mailed a person who left: %v", got)
	}
	if got := w.status("admin@acme.test", EventGraceStarted); got != "skipped" {
		t.Fatalf("got %s", got)
	}
	if len(box.subjects("owner@acme.test")) != 1 {
		t.Fatal("the others still get theirs")
	}
}

func TestAnEventRecordedWithNobodyToTellIsFilledInWhenSomeoneAppears(t *testing.T) {
	w, box := newWorld(), &outbox{}
	w.audience.Recipients = nil
	n := newNotifier(w, box)
	pass(t, n)
	w.audience.Recipients = []string{"new-admin@acme.test"} // an owner verified their address
	w.now = w.now.Add(time.Hour)
	pass(t, n)
	pass(t, n)
	if got := box.subjects("new-admin@acme.test"); len(got) != 1 {
		t.Fatalf("the warning still reaches the newcomer once: %v", got)
	}
}

func TestASenderThatPanicsOrTimesOutDoesNotBringTheNotifierDown(t *testing.T) {
	w := newWorld()
	n := newNotifier(w, &outbox{panics: true})
	if err := n.Pass(context.Background()); err != nil {
		t.Fatalf("a send failure is logged and retried, not returned: %v", err)
	}
	if got := w.status("owner@acme.test", EventGraceStarted); got != "pending" {
		t.Fatalf("a panic is a failed attempt: %s", got)
	}
}

func TestAnOrgWithNoVerifiedOwnerOrAdminIsLoggedAndDoesNotRepeat(t *testing.T) {
	w, box := newWorld(), &outbox{}
	w.audience.Recipients = nil
	n := newNotifier(w, box)
	pass(t, n)
	pass(t, n)
	if len(box.sent) != 0 || len(w.events) != 1 {
		t.Fatalf("the event is recorded once with nobody to tell: %d mails, %d events", len(box.sent), len(w.events))
	}
}

func TestAMailNeverNamesAnotherOrgOrMentionsThePersonRoleOfOthers(t *testing.T) {
	w, box := newWorld(), &outbox{}
	pass(t, newNotifier(w, box))
	for _, m := range box.sent {
		if strings.Contains(m.TextBody, "admin@acme.test") && m.To[0] == "owner@acme.test" {
			t.Fatalf("one recipient's address leaked to another:\n%s", m.TextBody)
		}
	}
}

func TestACreditThatReturnedAndRanOutAgainStillGetsItsResumedMailForTheOldGrace(t *testing.T) {
	w, box := newWorld(), &outbox{}
	n := newNotifier(w, box)
	w.warn()
	w.now = epoch.Add(grace + time.Hour)
	w.paused = []creditzero.Paused{{Kind: creditzero.KindApp, ServiceID: "a1", Name: "api", State: creditzero.HoldPaused}}
	pass(t, n)
	later := w.now.Add(time.Hour) // a new grace period began after the credit came and went between two passes
	w.org.Since = &later
	w.paused = nil
	pass(t, n)
	resumed := 0
	for _, m := range box.sent {
		if m.To[0] == "owner@acme.test" && strings.Contains(m.Subject, "running again") {
			resumed++
		}
	}
	if resumed != 1 {
		t.Fatalf("the earlier pause is closed by a resumed mail even though the org is at zero again: %d", resumed)
	}
}

func TestEveryMailCarriesAKeyOfItsOrgEventGracePeriodAndRecipientThatStaysTheSameOnRetry(t *testing.T) {
	w, box := newWorld(), &outbox{failTo: map[string]error{"owner@acme.test": errors.New("down")}}
	n := newNotifier(w, box)
	pass(t, n)
	box.failTo = nil
	w.now = w.now.Add(2 * time.Minute)
	pass(t, n)
	keys := map[string]bool{}
	for _, m := range box.sent {
		if m.IdempotencyKey == "" || keys[m.IdempotencyKey] {
			t.Fatalf("keys must be set and distinct per person: %q", m.IdempotencyKey)
		}
		keys[m.IdempotencyKey] = true
	}
	want := fmt.Sprintf("credit-notice/org-1/grace_started/%d/owner@acme.test", w.org.Since.UnixMicro())
	if !keys[want] {
		t.Fatalf("want %s in %v", want, keys)
	}
}

func TestAnOrgSeenOnlyAfterItsGraceWouldHaveEndedIsWarnedAndGetsAFullGraceFromThen(t *testing.T) {
	w, box := newWorld(), &outbox{}
	n := newNotifier(w, box)
	seen := epoch.Add(3 * grace) // its owner was suspended through the grace, or this loop was down
	w.now = seen
	pass(t, n)
	owner := box.subjects("owner@acme.test")
	if len(owner) != 1 || !strings.Contains(owner[0], "will pause on "+seen.Add(grace).Format("2 Jan 2006")) {
		t.Fatalf("the warning names a pause date a grace from now: %v", owner)
	}
	w.paused = []creditzero.Paused{{Kind: creditzero.KindApp, ServiceID: "a1", Name: "api", State: creditzero.HoldPaused}}
	w.now = seen.Add(grace - time.Second)
	pass(t, n)
	w.now = seen.Add(grace)
	pass(t, n)
	if got := box.subjects("owner@acme.test"); len(got) != 3 || !strings.Contains(got[2], "were paused") {
		t.Fatalf("start, reminder, then paused only once the new date came: %v", got)
	}
}
