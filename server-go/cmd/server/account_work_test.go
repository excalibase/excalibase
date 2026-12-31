package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// askedKinds says which kinds of row a server asks for.
type askedKinds struct {
	storage.DueWorkStore
	kinds chan string
}

func (a askedKinds) ClaimDueWork(_ context.Context, _ string, _ time.Time, _ time.Duration, _ int, kinds []string) ([]storage.DueWork, error) {
	for _, kind := range kinds {
		select {
		case a.kinds <- kind:
		default:
		}
	}
	return nil, nil
}

// Suspended and released accounts are both looked for: without one of the two loops that half waits for a click again.
func TestStartAccountWorkLooksForSuspendedAndReleasedAccounts(t *testing.T) {
	due := askedKinds{kinds: make(chan string, 100)}
	defer startAccountWork(due, adminconsole.NewSuspensionService(nil, nil, nil))()
	seen, end := map[string]bool{}, time.After(3*dueWorkPoll+10*time.Second)
	for !seen[storage.DueAccountClose] || !seen[storage.DueAccountOpen] {
		select {
		case kind := <-due.kinds:
			seen[kind] = true
		case <-end:
			t.Fatalf("asked only for %v", seen)
		}
	}
}

type noDueRows struct {
	storage.DueWorkStore
	claimed chan string
}

func (n noDueRows) ClaimDueWork(_ context.Context, owner string, _ time.Time, _ time.Duration, _ int, _ []string) ([]storage.DueWork, error) {
	select {
	case n.claimed <- owner:
	default:
	}
	return nil, nil
}

// The pass claims on its own once started, and a server without the table or the service starts without one.
func TestStartAccountWorkLooksForRowsByItself(t *testing.T) {
	suspensions := adminconsole.NewSuspensionService(nil, nil, nil)
	defer startAccountWork(struct{}{}, adminconsole.NewSuspensionService(nil, nil, nil))()
	startAccountWork(noDueRows{}, nil)()
	due := noDueRows{claimed: make(chan string, 1)}
	stop := startAccountWork(due, suspensions)
	defer stop()
	select {
	case <-due.claimed:
	case <-time.After(dueWorkPoll + time.Minute):
		t.Fatal("no claim without a click")
	}
}

// countedClaims counts what a server asks for.
type countedClaims struct {
	storage.DueWorkStore
	claims *atomic.Int32
}

func (c countedClaims) ClaimDueWork(context.Context, string, time.Time, time.Duration, int, []string) ([]storage.DueWork, error) {
	c.claims.Add(1)
	return nil, nil
}

// A server that goes away takes no new account: one it took now would wait for the end of its lease.
func TestAStoppedServerTakesNoMoreAccounts(t *testing.T) {
	due := countedClaims{claims: new(atomic.Int32)}
	stop := startAccountWork(due, adminconsole.NewSuspensionService(nil, nil, nil))
	for end := time.Now().Add(time.Minute); due.claims.Load() < 2 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	time.Sleep(dueWorkPoll / 2)
	before := due.claims.Load()
	time.Sleep(2 * dueWorkPoll)
	if after := due.claims.Load(); before < 2 || after != before {
		t.Errorf("%d claims before the stop, %d after it", before, after)
	}
}
