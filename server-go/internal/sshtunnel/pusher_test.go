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
	// log, when set, records what the push closes, as the store does in the closing transaction.
	log *memLog
}

func (s *scopeService) Push(ctx context.Context, scope Scope, reason string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scopes = append(s.scopes, scope)
	if s.err != nil {
		return nil, s.err
	}
	ids := s.answer[scope]
	if len(ids) > 0 && s.log != nil {
		return ids, s.log.RecordClosures(ctx, ids, reason)
	}
	return ids, nil
}

func (s *scopeService) asked() []Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.scopes)
}

func notification(payload string) *pq.Notification {
	return &pq.Notification{Channel: NotifyChannel, Extra: payload}
}

func quietLog(string, ...any) {
	// the tests read what was recorded, not what was logged
}

// runPusher feeds the notifications in and waits for the loop to drain them.
func runPusher(t *testing.T, svc pushService, log *memLog, events *Events, notes ...*pq.Notification) {
	t.Helper()
	feed := make(chan *pq.Notification, len(notes))
	for _, n := range notes {
		feed <- n
	}
	close(feed)
	done := make(chan struct{})
	go func() {
		NewPusher(svc, log, events, quietLog).Run(context.Background(), feed)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatal("the pusher did not drain its notifications")
	}
}

func TestPusher_ANotificationBecomesARecordedClosureEveryPollGets(t *testing.T) {
	log := newMemLog()
	events := NewEvents(log, time.Hour)
	cursor := cursorNow(events)
	svc := &scopeService{answer: map[Scope][]string{{KeyID: keyX}: {"sshs_a"}}, log: log}
	runPusher(t, svc, log, events, notification(`{"kind":"key_revoked","subject":"`+keyX+`"}`))
	if got := svc.asked(); !slices.Equal(got, []Scope{{KeyID: keyX}}) {
		t.Fatalf("asked %v", got)
	}
	if got := log.reasons(); !slices.Equal(got, []string{"key_revoked"}) {
		t.Fatalf("recorded %v", got)
	}
	if got := pollEvents(NewEvents(log, time.Hour), cursor, time.Hour); !slices.Equal(got.Close, []string{"sshs_a"}) {
		t.Fatalf("a poll on another replica got %+v", got)
	}
}

func TestPusher_ANotificationThatClosesNothingRecordsNothing(t *testing.T) {
	log := newMemLog()
	runPusher(t, &scopeService{}, log, NewEvents(log, time.Hour), notification(`{"kind":"switch_changed","subject":"proj-p"}`))
	if got := log.reasons(); len(got) != 0 {
		t.Fatalf("recorded %v", got)
	}
}

// A recorded closure's notification wakes this replica's polls and asks for no push.
func TestPusher_AClosureNotificationOnlyWakesThePolls(t *testing.T) {
	log := newMemLog()
	events := NewEvents(log, time.Hour)
	cursor := cursorNow(events)
	got := make(chan Batch, 1)
	go func() { got <- pollEvents(events, cursor, time.Hour) }()
	waitForReads(t, log, 2)
	noErr(t, log.RecordClosures(context.Background(), []string{"sshs_a"}, "key_revoked"))
	svc := &scopeService{}
	runPusher(t, svc, log, events, notification(`{"kind":"closure_added","subject":"1"}`))
	select {
	case batch := <-got:
		if !slices.Equal(batch.Close, []string{"sshs_a"}) {
			t.Fatalf("woken with %+v", batch)
		}
	case <-time.After(patience):
		t.Fatal("the poll was not woken")
	}
	if len(svc.asked()) != 0 {
		t.Fatalf("pushed %v", svc.asked())
	}
}

// A reconnect can have lost notifications: every bastion is told to look at all its tunnels.
func TestPusher_AReconnectRecordsAResync(t *testing.T) {
	log := newMemLog()
	events := NewEvents(log, time.Hour)
	cursor := cursorNow(events)
	runPusher(t, &scopeService{}, log, events, nil)
	if got := pollEvents(events, cursor, time.Hour); !got.Resync {
		t.Fatalf("got %+v", got)
	}
	if got := log.reasons(); !slices.Equal(got, []string{resyncReconnected}) {
		t.Fatalf("recorded %v", got)
	}
}

// A database that cannot take the resync delays it; it is recorded once the database answers again.
func TestPusher_AResyncIsRetriedUntilTheDatabaseTakesIt(t *testing.T) {
	log := newMemLog()
	log.failResyncs = 2
	NewPusher(&scopeService{}, log, NewEvents(log, time.Hour), quietLog).Resync(context.Background(), resyncListening)
	if got := log.reasons(); !slices.Equal(got, []string{resyncListening}) {
		t.Fatalf("recorded %v", got)
	}
}

// With the database gone for good the resync gives up when the pusher stops.
func TestPusher_AResyncThatIsNeverTakenStopsWithThePusher(t *testing.T) {
	log := newMemLog()
	log.failResyncs = -1
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	NewPusher(&scopeService{}, log, NewEvents(log, time.Hour), quietLog).Resync(ctx, resyncListening)
	if got := log.reasons(); len(got) != 0 {
		t.Fatalf("recorded %v", got)
	}
}

func TestPusher_AGarbageNotificationIsSkippedAndTheNextOneStillWorks(t *testing.T) {
	log := newMemLog()
	svc := &scopeService{}
	runPusher(t, svc, log, NewEvents(log, time.Hour), notification(`not json`), notification(`{"kind":"other","subject":"x"}`),
		notification(`{"kind":"project_changed","subject":"proj-p"}`))
	if got := svc.asked(); !slices.Equal(got, []Scope{{ProjectID: "proj-p"}}) {
		t.Fatalf("asked %v", got)
	}
}

// A push that fails is not silent: the 30 s recheck is the fallback, and every poll is told to run one now.
func TestPusher_AFailedPushRecordsAResync(t *testing.T) {
	log := newMemLog()
	events := NewEvents(log, time.Hour)
	cursor := cursorNow(events)
	runPusher(t, &scopeService{err: errors.New("db down")}, log, events, notification(`{"kind":"key_revoked","subject":"`+keyX+`"}`))
	if got := pollEvents(events, cursor, time.Hour); !got.Resync {
		t.Fatalf("got %+v", got)
	}
	if got := log.reasons(); !slices.Equal(got, []string{resyncPushFailed}) {
		t.Fatalf("recorded %v", got)
	}
}

// A closure decided but not recorded would reach no poll: every poll is told to recheck instead.
func TestPusher_AClosureThatCannotBeRecordedRecordsAResync(t *testing.T) {
	log := newMemLog()
	log.recordErr = errors.New("insert refused")
	svc := &scopeService{answer: map[Scope][]string{{KeyID: keyX}: {"sshs_a"}}, log: log}
	runPusher(t, svc, log, NewEvents(log, time.Hour), notification(`{"kind":"key_revoked","subject":"`+keyX+`"}`))
	if got := log.reasons(); !slices.Equal(got, []string{resyncPushFailed}) {
		t.Fatalf("recorded %v", got)
	}
}

func TestPusher_StopsWhenItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	log := newMemLog()
	go func() {
		NewPusher(&scopeService{}, log, NewEvents(log, time.Hour), quietLog).Run(ctx, make(chan *pq.Notification))
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatal("did not stop")
	}
}
