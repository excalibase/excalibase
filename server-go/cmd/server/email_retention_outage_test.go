package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

// firstDueFails is a store that at times cannot say which address is due first.
type firstDueFails struct {
	*accountsAsked
	fail bool
}

func (a *firstDueFails) FirstDeletedAccountDue(c context.Context, at time.Time) (time.Time, bool, error) {
	if a.fail {
		return time.Time{}, false, errors.New("our database does not answer")
	}
	return a.accountsAsked.FirstDeletedAccountDue(c, at)
}

// An open alert stays open while our database does not answer, and no second one comes.
func TestTheAddressAlertStaysWhileOurDatabaseDoesNotAnswer(t *testing.T) {
	captureRetentionLog(t)
	work := &firstDueFails{accountsAsked: &accountsAsked{asked: []time.Time{retentionClock.Add(-2 * accountdelete.HashAddressAfter)}}}
	pass, n, alerts := newPass(&fakeRetentionWork{}, true)
	pass.work = work
	pass.refuse = func(context.Context) error { return errors.New("no") }
	for i := range 30 {
		work.fail = i%3 == 1
		pass.run(t.Context())
	}
	if n.raised != 1 || n.resolved != 0 || len(alerts.GetActiveAlerts()) != 1 {
		t.Errorf("raised %d, resolved %d, open %d", n.raised, n.resolved, len(alerts.GetActiveAlerts()))
	}
}
