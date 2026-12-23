package accountdelete

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// EXC-1134: a held deletion mails nothing, and one whose date a lifted suspension moved gets a new cancel link.

// fakeRenewMail is the mail with a new cancel link.
type fakeRenewMail struct {
	renewed    string
	renewedDue time.Time
	renewErr   error
}

func (n *fakeRenewMail) CancelLinkRenewed(_ context.Context, _ string, due time.Time, token string) error {
	if n.renewErr == nil {
		n.renewed, n.renewedDue = token, due
	}
	return n.renewErr
}

// fakeOwedLinks are the cancel links a lifted suspension left owed.
type fakeOwedLinks struct {
	expired   []string
	expireErr error
	owedLinks []OwedLink
	linkHash  string
	linkDue   time.Time
}

func (f *fakeStore) ExpireHolds(context.Context, time.Duration) ([]string, error) {
	return f.expired, f.expireErr
}

func (f *fakeStore) OwedCancelLinks(context.Context) ([]OwedLink, error) { return f.owedLinks, nil }

func (f *fakeStore) RecordCancelLink(_ context.Context, _, hash string, due time.Time) (bool, error) {
	f.linkHash, f.linkDue, f.owedLinks = hash, due, nil
	return true, nil
}

func TestStuckHolder_ASuspendedHolderIsNotMailed(t *testing.T) {
	held := deleteNowStuck()
	held.Suspended = true
	w := newStuckWorld(held)
	w.svc.RunDue(context.Background())
	if len(w.stuck.claimed) != 0 || len(w.mail.sent) != 0 {
		t.Fatalf("a suspended holder was mailed: claimed %v sent %v", w.stuck.claimed, w.mail.sent)
	}
}

func owedHarness() *harness {
	h := newHarness(soloHoldings())
	h.store.owedLinks = []OwedLink{{UserID: testUser, Email: testEmail, RequestedAt: testNow}}
	return h
}

func TestRunDue_MailsTheNewCancelLinkOnceAndStartsTheSevenDaysThen(t *testing.T) {
	h := owedHarness()
	h.svc.RunDue(context.Background())
	if h.mail.renewed == "" || h.store.linkHash != HashToken(h.mail.renewed) || !h.store.linkDue.Equal(testNow.Add(GracePeriod)) {
		t.Fatalf("mailed %q, stored %q due %v", h.mail.renewed, h.store.linkHash, h.store.linkDue)
	}
	h.mail.renewed = ""
	h.svc.RunDue(context.Background())
	if h.mail.renewed != "" {
		t.Fatal("mailed again")
	}
}

func TestRunDue_AMailThatFailsRecordsNothingAndIsTriedAgain(t *testing.T) {
	h := owedHarness()
	h.mail.renewErr = errors.New("mail server down")
	if report := h.svc.RunDue(context.Background()); report.Failed != 1 || h.store.linkHash != "" {
		t.Fatalf("report %+v recorded %q", report, h.store.linkHash)
	}
	h.mail.renewErr = nil
	h.svc.RunDue(context.Background())
	if h.store.linkHash == "" {
		t.Fatal("not tried again")
	}
}

func TestRunDue_WithoutMailTheNewLinkStaysOwed(t *testing.T) {
	h := owedHarness()
	h.mail.canMail = false
	h.svc.RunDue(context.Background())
	if h.store.linkHash != "" || h.mail.renewed != "" {
		t.Fatal("recorded with no way to send it")
	}
}

// Lifted on day 15, five days are left, and the mail says that date.
func TestRunDue_ANewLinkNeverReachesPastTheDeadline(t *testing.T) {
	h := owedHarness()
	h.store.owedLinks[0].RequestedAt = testNow.Add(-15 * 24 * time.Hour)
	h.svc.RunDue(context.Background())
	if want := testNow.Add(5 * 24 * time.Hour); !h.store.linkDue.Equal(want) || !h.mail.renewedDue.Equal(want) {
		t.Fatalf("recorded %v mailed %v, want %v", h.store.linkDue, h.mail.renewedDue, want)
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
