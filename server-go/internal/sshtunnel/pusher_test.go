package sshtunnel

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
)

// scopeService is a push target that answers from a script.
type scopeService struct {
	mu     sync.Mutex
	scopes []Scope
	answer map[Scope][]string
	err    error
	seqErr error
	// seqFailures is how many draws fail before the database answers again.
	seqFailures int
	next        uint64
}

func (s *scopeService) Push(_ context.Context, scope Scope) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scopes = append(s.scopes, scope)
	return s.answer[scope], s.err
}

func (s *scopeService) NextEventSeq(context.Context) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seqErr != nil {
		return 0, s.seqErr
	}
	if s.seqFailures > 0 {
		s.seqFailures--
		return 0, errors.New("db down")
	}
	s.next++
	return 1000 + s.next, nil
}

func (s *scopeService) asked() []Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.scopes)
}

func notification(payload string) *pq.Notification {
	return &pq.Notification{Channel: NotifyChannel, Extra: payload}
}

// runPusher feeds the notifications in and waits for the loop to drain them.
func runPusher(t *testing.T, svc pushService, events *Events, notes ...*pq.Notification) {
	t.Helper()
	feed := make(chan *pq.Notification, len(notes))
	for _, n := range notes {
		feed <- n
	}
	close(feed)
	done := make(chan struct{})
	go func() {
		NewPusher(svc, events, func(string, ...any) {}).Run(context.Background(), feed)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatal("the pusher did not drain its notifications")
	}
}

func TestPusher_ANotificationBecomesAPushThatWakesThePolls(t *testing.T) {
	events := NewEvents(8)
	cursor := pollEvents(events, "", 0).Cursor
	svc := &scopeService{answer: map[Scope][]string{{KeyID: keyX}: {"sshs_a"}}}
	runPusher(t, svc, events, notification(`{"kind":"key_revoked","subject":"`+keyX+`","seq":7}`))
	if got := svc.asked(); !slices.Equal(got, []Scope{{KeyID: keyX}}) {
		t.Fatalf("asked %v", got)
	}
	if got := pollEvents(events, cursor, time.Hour); !slices.Equal(got.Close, []string{"sshs_a"}) {
		t.Fatalf("poll got %+v", got)
	}
}

func TestPusher_ANotificationThatClosesNothingWakesNobody(t *testing.T) {
	events := NewEvents(8)
	cursor := pollEvents(events, "", 0).Cursor
	runPusher(t, &scopeService{}, events, notification(`{"kind":"switch_changed","subject":"proj-p","seq":8}`))
	got := pollEvents(events, cursor, 10*time.Millisecond)
	if got.Resync || len(got.Close) != 0 || got.Cursor != "8" {
		t.Fatalf("a change that closed nothing: %+v", got)
	}
}

// A reconnect can have lost notifications: every bastion is told to look at all its tunnels.
func TestPusher_AReconnectAsksEveryPollForAFullRecheck(t *testing.T) {
	events := NewEvents(8)
	cursor := pollEvents(events, "", 0).Cursor
	runPusher(t, &scopeService{}, events, nil)
	if got := pollEvents(events, cursor, time.Hour); !got.Resync {
		t.Fatalf("got %+v", got)
	}
}

// The listener only reports a reconnect, never its first connection: a change made while it was
// still connecting is lost, so the first thing after LISTEN is a resync.
func TestPusher_ResyncAfterListenAsksEveryEarlierCursorForAFullRecheck(t *testing.T) {
	events := NewEvents(8)
	cursor := pollEvents(events, "", 0).Cursor
	NewPusher(&scopeService{}, events, func(string, ...any) {}).Resync(context.Background())
	got := pollEvents(events, cursor, time.Hour)
	if !got.Resync || got.Cursor == cursor {
		t.Fatalf("got %+v", got)
	}
	if next := pollEvents(events, got.Cursor, 10*time.Millisecond); next.Resync {
		t.Fatalf("the cursor it handed out resynced again: %+v", next)
	}
}

// A database that cannot hand out a number delays the resync; it never makes one up. The
// resync lands with the database's own number once it answers again.
func TestPusher_AResyncWaitsForADatabaseNumberInsteadOfInventingOne(t *testing.T) {
	events := NewEvents(8)
	cursor := pollEvents(events, "", 0).Cursor
	NewPusher(&scopeService{seqFailures: 2}, events, func(string, ...any) {}).Resync(context.Background())
	if got := pollEvents(events, cursor, 10*time.Millisecond); !got.Resync || got.Cursor != "1001" {
		t.Fatalf("got %+v, want a resync at the database's number 1001", got)
	}
}

// The resync's cursor cannot collide with a real change: the change the sequence numbers next
// still reaches a poll holding the cursor the failed draw led to.
func TestPusher_TheChangeAfterAFailedDrawStillReachesThePollThatResynced(t *testing.T) {
	events := NewEvents(8)
	svc := &scopeService{seqFailures: 1, answer: map[Scope][]string{{KeyID: keyX}: {"sshs_a"}}}
	NewPusher(svc, events, func(string, ...any) {}).Resync(context.Background())
	cursor := pollEvents(events, "", 0).Cursor
	runPusher(t, svc, events, notification(`{"kind":"key_revoked","subject":"`+keyX+`","seq":1}`))
	if got := pollEvents(events, cursor, 50*time.Millisecond); !slices.Equal(got.Close, []string{"sshs_a"}) {
		t.Fatalf("the next real change was lost behind the resync cursor %s: %+v", cursor, got)
	}
}

// With the database gone for good the resync gives up when the pusher stops, leaving every
// cursor where it was rather than moving it to a number no change has had.
func TestPusher_AResyncThatNeverGetsANumberLeavesTheCursorAlone(t *testing.T) {
	events := NewEvents(8)
	events.Publish(5, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	NewPusher(&scopeService{seqErr: errors.New("db down")}, events, func(string, ...any) {}).Resync(ctx)
	if events.Seq() != 5 {
		t.Fatalf("the cursor moved to %d without a database number", events.Seq())
	}
}

// Numbers are drawn before commit, so a change can arrive after one with a higher number. A poll
// already past that higher number still gets the closure, at once, under a fresh number.
func TestPusher_AClosureThatCommitsAfterAHigherNumberStillReachesAPollPastIt(t *testing.T) {
	events := NewEvents(8)
	svc := &scopeService{answer: map[Scope][]string{{KeyID: keyX}: {"sshs_a"}}}
	runPusher(t, svc, events, notification(`{"kind":"switch_changed","subject":"proj-p","seq":11}`))
	cursor := pollEvents(events, "", 0).Cursor
	if cursor != "11" {
		t.Fatalf("cursor %s", cursor)
	}
	runPusher(t, svc, events, notification(`{"kind":"key_revoked","subject":"`+keyX+`","seq":10}`))
	got := pollEvents(events, cursor, 50*time.Millisecond)
	if !slices.Equal(got.Close, []string{"sshs_a"}) || got.Cursor != "1001" {
		t.Fatalf("a poll at 11 missed the closure numbered 10: %+v", got)
	}
}

// A late change that closed nothing has nothing to deliver: no number is drawn for it.
func TestPusher_ALateChangeThatClosedNothingDrawsNoNumber(t *testing.T) {
	events := NewEvents(8)
	svc := &scopeService{}
	runPusher(t, svc, events, notification(`{"kind":"switch_changed","subject":"proj-p","seq":11}`),
		notification(`{"kind":"switch_changed","subject":"proj-q","seq":10}`))
	if svc.next != 0 || events.Seq() != 11 {
		t.Fatalf("drew %d numbers, cursor %d", svc.next, events.Seq())
	}
}

// Another replica's resync is announced with its number, so this replica's cursor moves past it
// and a later change numbered below it is seen as late.
func TestPusher_AnotherReplicasResyncMovesTheCursorWithoutResyncingHere(t *testing.T) {
	events := NewEvents(8)
	cursor := pollEvents(events, "", 0).Cursor
	svc := &scopeService{err: ErrEmptyScope}
	runPusher(t, svc, events, notification(`{"kind":"number_drawn","seq":40}`))
	got := pollEvents(events, cursor, 10*time.Millisecond)
	if got.Resync || got.Cursor != "40" || len(svc.asked()) != 0 || svc.next != 0 {
		t.Fatalf("got %+v, pushed %v, drew %d", got, svc.asked(), svc.next)
	}
}

func TestPusher_AGarbageNotificationIsSkippedAndTheNextOneStillWorks(t *testing.T) {
	events := NewEvents(8)
	svc := &scopeService{}
	runPusher(t, svc, events, notification(`not json`), notification(`{"kind":"other","subject":"x"}`),
		notification(`{"kind":"project_changed","subject":"proj-p","seq":9}`))
	if got := svc.asked(); !slices.Equal(got, []Scope{{ProjectID: "proj-p"}}) {
		t.Fatalf("asked %v", got)
	}
}

// A push that fails is not silent: the 30 s recheck is the fallback, and every poll is told to run one now.
func TestPusher_AFailedPushAsksEveryPollForAFullRecheck(t *testing.T) {
	events := NewEvents(8)
	cursor := pollEvents(events, "", 0).Cursor
	var logged []string
	feed := make(chan *pq.Notification, 1)
	feed <- notification(`{"kind":"key_revoked","subject":"` + keyX + `","seq":7}`)
	close(feed)
	NewPusher(&scopeService{err: errors.New("db down")}, events, func(format string, _ ...any) { logged = append(logged, format) }).Run(context.Background(), feed)
	if got := pollEvents(events, cursor, time.Hour); !got.Resync {
		t.Fatalf("got %+v", got)
	}
	if len(logged) == 0 {
		t.Fatal("the failure was not logged")
	}
}

func TestPusher_StopsWhenItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		NewPusher(&scopeService{}, NewEvents(8), func(string, ...any) {}).Run(ctx, make(chan *pq.Notification))
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatal("did not stop")
	}
}
