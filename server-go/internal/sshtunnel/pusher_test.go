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
}

func (s *scopeService) Push(_ context.Context, scope Scope) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scopes = append(s.scopes, scope)
	return s.answer[scope], s.err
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
	runPusher(t, svc, events, notification(`{"kind":"key_revoked","subject":"`+keyX+`"}`))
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
	runPusher(t, &scopeService{}, events, notification(`{"kind":"switch_changed","subject":"proj-p"}`))
	if got := pollEvents(events, cursor, 10*time.Millisecond); got.Cursor != cursor {
		t.Fatalf("cursor moved: %+v", got)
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

func TestPusher_AGarbageNotificationIsSkippedAndTheNextOneStillWorks(t *testing.T) {
	events := NewEvents(8)
	svc := &scopeService{}
	runPusher(t, svc, events, notification(`not json`), notification(`{"kind":"other","subject":"x"}`),
		notification(`{"kind":"project_changed","subject":"proj-p"}`))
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
	feed <- notification(`{"kind":"key_revoked","subject":"` + keyX + `"}`)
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
