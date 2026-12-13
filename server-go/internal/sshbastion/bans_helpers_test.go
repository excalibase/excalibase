package sshbastion

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

var errTestDown = errors.New("control plane down")

// lockedClock is a fake clock the server's goroutines may read while a test
// moves it.
type lockedClock struct {
	mu sync.Mutex
	at time.Time
}

func newLockedClock() *lockedClock {
	return &lockedClock{at: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
}

func (c *lockedClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *lockedClock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(by)
}

// fakeDeny serves the same page to every pull and records each pull's cursor.
type fakeDeny struct {
	mu     sync.Mutex
	page   DenyPage
	err    error
	afters []string
}

func (d *fakeDeny) DenyAfter(_ context.Context, after string) (DenyPage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.afters = append(d.afters, after)
	if d.err != nil {
		return DenyPage{}, d.err
	}
	return d.page, nil
}

func (d *fakeDeny) serve(page DenyPage, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.page, d.err = page, err
}

func (d *fakeDeny) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.afters)
}

// fakeEvents records every batch of events it is sent.
type fakeEvents struct {
	mu      sync.Mutex
	batches [][]EventReport
	fail    error
}

func (e *fakeEvents) SendEvents(_ context.Context, events []EventReport) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.fail != nil {
		return e.fail
	}
	e.batches = append(e.batches, slices.Clone(events))
	return nil
}

func (e *fakeEvents) sent() []EventReport {
	e.mu.Lock()
	defer e.mu.Unlock()
	var all []EventReport
	for _, batch := range e.batches {
		all = append(all, batch...)
	}
	return all
}

func (e *fakeEvents) withOutcome(outcome string) []EventReport {
	var out []EventReport
	for _, event := range e.sent() {
		if event.Outcome == outcome {
			out = append(out, event)
		}
	}
	return out
}

// fakeRecheck answers every recheck with closeIDs (or err) and records the
// ids it was asked about.
type fakeRecheck struct {
	mu       sync.Mutex
	closeIDs []string
	err      error
	asked    [][]string
}

func (r *fakeRecheck) Recheck(_ context.Context, ids []string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, slices.Clone(ids))
	if r.err != nil {
		return nil, r.err
	}
	return slices.Clone(r.closeIDs), nil
}

func (r *fakeRecheck) answer(closeIDs []string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeIDs, r.err = closeIDs, err
}

func (r *fakeRecheck) calls() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

// seqAuthorizer allows every open under a fresh session id, so each forward
// can be told apart.
type seqAuthorizer struct {
	mu    sync.Mutex
	next  int
	calls int
}

func (a *seqAuthorizer) Authorize(_ context.Context, _ AuthorizeRequest) (Grant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.next++
	a.calls++
	grant := allowAll().grant
	grant.SessionID = sessionID(a.next)
	return grant, nil
}

func (a *seqAuthorizer) callCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

// newBareServer builds a server that is never served, for the tests that
// drive one step by hand.
func newBareServer(t *testing.T, configure func(*Config)) *Server {
	t.Helper()
	cfg := Config{HostKey: newHostKey(t), Keys: newFakeKeys(), Authorizer: allowAll(), Dialer: &fakeDialer{}, Reports: &fakeSink{},
		DenyList: &fakeDeny{}, Events: &fakeEvents{}, Rechecker: &fakeRecheck{}}
	if configure != nil {
		configure(&cfg)
	}
	server, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return server
}
