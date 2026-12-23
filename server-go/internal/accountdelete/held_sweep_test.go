package accountdelete

import (
	"context"
	"testing"
	"time"
)

// EXC-1134: a held deletion mails nothing, and one whose date a lifted suspension moved gets a new cancel link.

// fakeOwedLinks are the cancel links a lifted suspension left owed.
type fakeOwedLinks struct {
	owedLinks []string
	linkEmail string
	linkDue   time.Time
	linkHash  string
}

func (f *fakeStore) OwedCancelLinks(context.Context) ([]string, error) { return f.owedLinks, nil }

func (f *fakeStore) ClaimCancelLink(_ context.Context, _, hash string) (string, time.Time, bool, error) {
	f.linkHash, f.owedLinks = hash, nil
	return f.linkEmail, f.linkDue, true, nil
}

func TestStuckHolder_ASuspendedHolderIsNotMailed(t *testing.T) {
	held := deleteNowStuck()
	held.Blockers = append(held.Blockers, Blocker{Kind: BlockerSuspension})
	w := newStuckWorld(held)
	w.svc.RunDue(context.Background())
	if len(w.stuck.claimed) != 0 || len(w.mail.sent) != 0 {
		t.Fatalf("a suspended holder was mailed: claimed %v sent %v", w.stuck.claimed, w.mail.sent)
	}
}

func TestRunDue_MailsTheNewCancelLinkOnce(t *testing.T) {
	h := newHarness(soloHoldings())
	h.store.owedLinks, h.store.linkEmail, h.store.linkDue = []string{testUser}, testEmail, testNow.Add(GracePeriod)
	h.svc.RunDue(context.Background())
	if h.mail.cancelToken == "" || h.store.linkHash != HashToken(h.mail.cancelToken) {
		t.Fatalf("mailed %q, stored %q", h.mail.cancelToken, h.store.linkHash)
	}
	h.mail.cancelToken = ""
	h.svc.RunDue(context.Background())
	if h.mail.cancelToken != "" {
		t.Fatal("mailed again")
	}
}

func TestRunDue_WithoutMailTheNewLinkStaysOwed(t *testing.T) {
	h := newHarness(soloHoldings())
	h.store.owedLinks, h.store.linkEmail, h.store.linkDue = []string{testUser}, testEmail, testNow.Add(GracePeriod)
	h.mail.canMail = false
	h.svc.RunDue(context.Background())
	if h.store.linkHash != "" || h.mail.cancelToken != "" {
		t.Fatal("the link was claimed with no way to send it")
	}
}
