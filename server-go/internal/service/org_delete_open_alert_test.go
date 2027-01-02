package service

import (
	"context"
	"errors"
	"testing"
	"time"
)

// orgDeleteOrders is the two lists of staff's orders, as the database gives them.
type orgDeleteOrders struct {
	open, ordered       []string
	openErr, orderedErr error
}

func orgAlertRig(t *testing.T) (*openDeletionRig, *orgDeleteOrders) {
	t.Helper()
	r, orders := newOpenDeletionRig(t), &orgDeleteOrders{}
	r.start = time.Now()
	r.escalator.SetOrgDeletesOpen(func(_ context.Context, longerThan time.Duration) ([]string, error) {
		if longerThan != time.Hour {
			t.Errorf("asked for %s", longerThan)
		}
		if orders.openErr != nil {
			return nil, orders.openErr
		}
		return orders.open, nil
	}, func(context.Context) ([]string, error) {
		if orders.orderedErr != nil {
			return nil, orders.orderedErr
		}
		return orders.ordered, nil
	})
	return r, orders
}

// orgTold runs one pass and fails the test unless staff were told this often and the alert of org is as said.
func (r *openDeletionRig) orgTold(t *testing.T, when string, raised, cleared int, org string, isOpen bool) {
	t.Helper()
	r.svc.RetryFailedRollbacks(context.Background())
	if r.mails.raised != raised || r.mails.cleared != cleared {
		t.Errorf("%s: staff told %d times and of the end %d times, want %d and %d", when, r.mails.raised, r.mails.cleared, raised, cleared)
	}
	if got := openPlatformAlerts(t, r.alerts)["org-deletion-open:"+org]; got != isOpen {
		t.Errorf("%s: the alert of %s is open: %t", when, org, got)
	}
}

func TestAnOrgDeleteThatStaysOpenIsToldToStaffOnce(t *testing.T) {
	r, orders := orgAlertRig(t)
	r.orgTold(t, "nothing is ordered", 0, 0, "org-a", false)
	orders.ordered = []string{"org-a"}
	r.orgTold(t, "ordered a moment ago", 0, 0, "org-a", false)
	orders.open = []string{"org-a"}
	r.orgTold(t, "over an hour", 1, 0, "org-a", true)
	r.orgTold(t, "the next pass", 1, 0, "org-a", true)
	orders.open, orders.ordered = []string{"org-a", "org-b"}, []string{"org-a", "org-b"}
	r.orgTold(t, "a second organisation", 2, 0, "org-b", true)
	orders.open, orders.ordered = []string{"org-b"}, []string{"org-b"}
	r.orgTold(t, "the first one is gone", 2, 1, "org-a", false)
}

func TestAnOrgDeleteOrderedAgainKeepsItsAlertOpen(t *testing.T) {
	r, orders := orgAlertRig(t)
	orders.open, orders.ordered = []string{"org-a"}, []string{"org-a"}
	r.orgTold(t, "over an hour", 1, 0, "org-a", true)
	orders.open = nil
	r.orgTold(t, "a second click made the order young", 1, 0, "org-a", true)
	orders.ordered = nil
	r.orgTold(t, "the organisation is gone", 1, 1, "org-a", false)
}

func TestAnUnreadListOfOrgDeletesClosesNoAlert(t *testing.T) {
	away := errors.New("the database is away")
	for name, fail := range map[string]func(*orgDeleteOrders){
		"the old orders": func(o *orgDeleteOrders) { o.openErr = away },
		"all orders":     func(o *orgDeleteOrders) { o.orderedErr = away },
	} {
		t.Run(name, func(t *testing.T) {
			r, orders := orgAlertRig(t)
			orders.open, orders.ordered = []string{"org-a"}, []string{"org-a"}
			r.orgTold(t, "over an hour", 1, 0, "org-a", true)
			fail(orders)
			orders.open, orders.ordered = nil, nil
			r.orgTold(t, "a list cannot be read", 1, 0, "org-a", true)
		})
	}
}
