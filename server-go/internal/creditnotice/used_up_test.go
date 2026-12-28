package creditnotice

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/creditzero"
)

const owner = "owner@acme.test"

// insideAllowance is a used-up org that runs nothing above its free allowance.
func insideAllowance() *world {
	w := newWorld()
	w.holdings = creditzero.Holdings{CPUMilli: 500, MemoryBytes: 512 * mib, Pausable: []creditzero.Service{{Kind: creditzero.KindDatabase, ServiceID: "p1", Name: "shopdb", CPUMilli: 500, MemoryBytes: 512 * mib}}}
	return w
}

func exactly(t *testing.T, box *outbox, want int) {
	t.Helper()
	if got := box.subjects(owner); len(got) != want {
		t.Fatalf("want %d mails, got %v", want, got)
	}
}

func TestAnOrgInsideItsAllowanceGetsExactlyOneUsedUpMail(t *testing.T) {
	w, box := insideAllowance(), &outbox{}
	n := newNotifier(w, box)
	for _, at := range []time.Duration{0, time.Minute, grace - time.Hour, grace, grace + 48*time.Hour} {
		w.now = epoch.Add(at)
		pass(t, n)
		pass(t, newNotifier(w, box))
	}
	exactly(t, box, 1)
	msg := box.sent[0]
	if msg.Subject != "Your Excalibase credit is used up" {
		t.Errorf("subject %q", msg.Subject)
	}
	for _, want := range []string{"Nothing you are running will be paused", "adding disk, or compute above your free allowance, is refused", "help@excalibase.test"} {
		if !strings.Contains(msg.TextBody, want) {
			t.Errorf("the mail must say %q:\n%s", want, msg.TextBody)
		}
	}
	for _, never := range []string{"shopdb", "apps", "services and growth are blocked", "will pause these"} {
		if strings.Contains(msg.TextBody, never) {
			t.Errorf("the mail must not say %q:\n%s", never, msg.TextBody)
		}
	}
}

func TestTheUsedUpMailWaitsForTheMailServiceAndGoesOnce(t *testing.T) {
	w, box := insideAllowance(), &outbox{failTo: map[string]error{owner: errors.New("provider down")}}
	n := newNotifier(w, box)
	pass(t, n)
	w.now = epoch.Add(grace + 24*time.Hour) // down for longer than the grace: nothing pauses, so the mail stays true
	box.failTo = nil
	pass(t, n)
	w.now = w.now.Add(retryMax)
	pass(t, n)
	exactly(t, box, 1)
}

func TestNoUsedUpMailWhenCreditCameBackBeforeTheSend(t *testing.T) {
	w, box := insideAllowance(), &outbox{failTo: map[string]error{owner: errors.New("provider down")}}
	n := newNotifier(w, box)
	pass(t, n)
	w.org.AtZero = false // the grant is in; the enforcer has not ended the grace yet
	w.now, box.failTo = w.now.Add(time.Hour), nil
	pass(t, n)
	exactly(t, box, 0)
	if got := w.status(owner, EventGraceStarted); got != "skipped" {
		t.Fatalf("status %s", got)
	}
}

func TestAnUnreadableBalanceHoldsTheMailBack(t *testing.T) {
	w, box := insideAllowance(), &outbox{}
	w.usedUpErr = errors.New("database down")
	n := newNotifier(w, box)
	pass(t, n)
	exactly(t, box, 0)
	w.usedUpErr, w.now = nil, w.now.Add(retryMax)
	pass(t, n)
	exactly(t, box, 1)
}

func TestCreditThatRunsOutAgainIsMailedAgain(t *testing.T) {
	w, box := insideAllowance(), &outbox{}
	n := newNotifier(w, box)
	pass(t, n)
	w.org.AtZero, w.org.Since = false, nil
	pass(t, n)
	again := epoch.Add(48 * time.Hour)
	w.org.AtZero, w.org.Since, w.now = true, &again, again
	pass(t, n)
	pass(t, n)
	exactly(t, box, 2)
}

func TestSomethingAboveTheAllowanceLaterIsWarnedWithItsPauseDate(t *testing.T) {
	w, box := insideAllowance(), &outbox{}
	above := newWorld().holdings
	n := newNotifier(w, box)
	pass(t, n)
	later := epoch.Add(grace + 24*time.Hour)
	w.holdings, w.now = above, later
	pass(t, n)
	pass(t, n)
	exactly(t, box, 2)
	msg := box.sent[len(box.sent)-1]
	if want := later.Add(grace).Format("2 Jan 2006"); !strings.Contains(msg.Subject, want) || !strings.Contains(msg.TextBody, "api") {
		t.Errorf("the warning gives a full grace from now (%s):\n%s\n%s", want, msg.Subject, msg.TextBody)
	}
	if box.sent[0].IdempotencyKey == msg.IdempotencyKey {
		t.Error("a mail provider would drop the pause warning as a repeat of the used-up mail")
	}
}

func TestAZeroGraceStillTellsAnOrgWithNothingToPause(t *testing.T) {
	w, box := insideAllowance(), &outbox{}
	n := newNotifier(w, box)
	n.grace = 0
	pass(t, n)
	pass(t, n)
	exactly(t, box, 1)
}

func TestAUsedUpOrgWithNoAddressIsMailedOnceOneAppears(t *testing.T) {
	w, box := insideAllowance(), &outbox{}
	w.audience.Recipients = nil
	n := newNotifier(w, box)
	pass(t, n)
	w.audience.Recipients = []string{owner}
	pass(t, n)
	pass(t, n)
	exactly(t, box, 1)
}

// A read or write that fails records nothing and mails nothing; the next pass does it, once.
func TestAFailedStepIsDoneOnceByALaterPass(t *testing.T) {
	for _, step := range []string{"holdings", "audience", "replace"} {
		w, box := insideAllowance(), &outbox{}
		n := newNotifier(w, box)
		pass(t, n)
		w.holdings, w.now = newWorld().holdings, epoch.Add(time.Hour)
		w.fail = map[string]error{step: errors.New("database down")}
		if err := n.Pass(context.Background()); err == nil {
			t.Fatalf("%s: the failure was swallowed", step)
		}
		exactly(t, box, 1)
		w.fail = nil
		pass(t, n)
		pass(t, n)
		exactly(t, box, 2)
	}
}

func TestAZeroGraceThatCannotBeReadSaysNothingYet(t *testing.T) {
	for _, step := range []string{"paused", "holdings", "audience"} {
		w, box := insideAllowance(), &outbox{}
		n := newNotifier(w, box)
		n.grace, w.fail = 0, map[string]error{step: errors.New("database down")}
		if err := n.Pass(context.Background()); err == nil {
			t.Fatalf("%s: the failure was swallowed", step)
		}
		exactly(t, box, 0)
	}
}

// Above the allowance with a database that is changing: no mail promises that nothing pauses; the
// next pass that can pick it sends the one true warning.
func TestAnOrgAboveItsAllowanceWaitsUntilItsServicesAreSettled(t *testing.T) {
	w, box := insideAllowance(), &outbox{}
	w.holdings.CPUMilli, w.holdings.Pausable = 5000, nil
	n := newNotifier(w, box)
	pass(t, n)
	exactly(t, box, 0)
	w.holdings.Pausable = []creditzero.Service{{Kind: creditzero.KindDatabase, ServiceID: "p1", Name: "shopdb", CPUMilli: 5000}}
	pass(t, n)
	pass(t, n)
	exactly(t, box, 1)
	if !strings.Contains(box.sent[0].Subject, "will pause on") {
		t.Errorf("subject %q", box.sent[0].Subject)
	}
}
