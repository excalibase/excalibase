package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

type recentAnnouncerSpy struct {
	mu      sync.Mutex
	windows []time.Duration
	ran     chan struct{}
}

func (s *recentAnnouncerSpy) AnnounceRecent(_ context.Context, window time.Duration) error {
	s.mu.Lock()
	s.windows = append(s.windows, window)
	s.mu.Unlock()
	s.ran <- struct{}{}
	return nil
}

func connectHandlers(t *testing.T, catchUp *suspensionCatchUp) nats.Options {
	t.Helper()
	var applied nats.Options
	for _, opt := range catchUp.options(nil) {
		if err := opt(&applied); err != nil {
			t.Fatalf("applying an option: %v", err)
		}
	}
	return applied
}

func waitRan(t *testing.T, spy *recentAnnouncerSpy) {
	t.Helper()
	select {
	case <-spy.ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the catch-up never ran")
	}
}

func TestEveryConnectAndReconnectReAnnouncesTheLastHour(t *testing.T) {
	spy := &recentAnnouncerSpy{ran: make(chan struct{}, 4)}
	catchUp := newSuspensionCatchUp(spy)
	catchUp.ready()
	applied := connectHandlers(t, catchUp)

	applied.ConnectedCB(nil)
	waitRan(t, spy)
	applied.ReconnectedCB(nil)
	waitRan(t, spy)

	if len(spy.windows) != 2 || spy.windows[0] != time.Hour || spy.windows[1] != time.Hour {
		t.Fatalf("windows = %v, want two of an hour", spy.windows)
	}
}

func TestACatchUpWaitsUntilTheAnnouncerIsWired(t *testing.T) {
	spy := &recentAnnouncerSpy{ran: make(chan struct{}, 4)}
	catchUp := newSuspensionCatchUp(spy)
	connectHandlers(t, catchUp).ConnectedCB(nil)

	select {
	case <-spy.ran:
		t.Fatal("the catch-up ran before the announcer was wired: it would announce to nobody")
	case <-time.After(100 * time.Millisecond):
	}
	catchUp.ready()
	waitRan(t, spy)
}

func TestAStoppedCatchUpNeverRuns(t *testing.T) {
	spy := &recentAnnouncerSpy{ran: make(chan struct{}, 4)}
	catchUp := newSuspensionCatchUp(spy)
	connectHandlers(t, catchUp).ConnectedCB(nil)
	catchUp.stop()
	catchUp.ready()

	select {
	case <-spy.ran:
		t.Fatal("a catch-up ran after stop")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestACatchUpAlsoReplaysThePausesOfTheLastHour(t *testing.T) {
	suspensions := &recentAnnouncerSpy{ran: make(chan struct{}, 4)}
	pauses := &recentAnnouncerSpy{ran: make(chan struct{}, 4)}
	catchUp := newSuspensionCatchUp(suspensions)
	catchUp.replayAlso(pauses)
	catchUp.ready()

	connectHandlers(t, catchUp).ConnectedCB(nil)
	waitRan(t, suspensions)
	waitRan(t, pauses)

	if len(pauses.windows) != 1 || pauses.windows[0] != time.Hour {
		t.Fatalf("pause windows = %v, want one of an hour", pauses.windows)
	}
}
