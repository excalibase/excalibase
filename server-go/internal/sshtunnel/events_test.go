package sshtunnel

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const patience = 5 * time.Second

func pollEvents(e *Events, after string, maxWait time.Duration) Batch {
	return e.Wait(context.Background(), after, maxWait)
}

func TestEvents_AFirstPollHasNoBaselineSoItAsksForAFullRecheck(t *testing.T) {
	e := NewEvents(8)
	got := pollEvents(e, "", time.Hour)
	if !got.Resync || got.Cursor == "" || len(got.Close) != 0 {
		t.Fatalf("first poll %+v", got)
	}
}

func TestEvents_APollWithTheCurrentCursorWaitsAndTimesOutEmpty(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	start := time.Now()
	got := pollEvents(e, cursor, 30*time.Millisecond)
	if got.Resync || len(got.Close) != 0 || got.Cursor != cursor {
		t.Fatalf("idle poll %+v, cursor was %s", got, cursor)
	}
	if time.Since(start) < 25*time.Millisecond {
		t.Fatal("returned before the wait ended")
	}
}

func TestEvents_APublishWakesAWaitingPollAtOnce(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	got := make(chan Batch, 1)
	go func() { got <- pollEvents(e, cursor, time.Hour) }()
	time.Sleep(20 * time.Millisecond)
	e.Publish([]string{"sshs_a", "sshs_b"})
	select {
	case batch := <-got:
		if !slices.Equal(batch.Close, []string{"sshs_a", "sshs_b"}) || batch.Resync || batch.Cursor == cursor {
			t.Fatalf("woken with %+v", batch)
		}
	case <-time.After(patience):
		t.Fatal("the poll was not woken")
	}
}

func TestEvents_EveryWaitingPollGetsTheClosures(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	var wg sync.WaitGroup
	results := make([]Batch, 3)
	for i := range results {
		wg.Go(func() { results[i] = pollEvents(e, cursor, time.Hour) })
	}
	time.Sleep(20 * time.Millisecond)
	e.Publish([]string{"sshs_a"})
	wg.Wait()
	for i, batch := range results {
		if !slices.Equal(batch.Close, []string{"sshs_a"}) {
			t.Errorf("poller %d got %+v", i, batch)
		}
	}
}

// A closure published between two polls is not lost: the next poll with the old cursor gets it.
func TestEvents_AClosureBetweenTwoPollsIsServedToTheNextOne(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	e.Publish([]string{"sshs_a"})
	e.Publish([]string{"sshs_a", "sshs_b"})
	got := pollEvents(e, cursor, time.Hour)
	if !slices.Equal(got.Close, []string{"sshs_a", "sshs_b"}) {
		t.Fatalf("got %+v, want each id once", got)
	}
	if again := pollEvents(e, got.Cursor, 10*time.Millisecond); len(again.Close) != 0 {
		t.Fatalf("served twice: %+v", again)
	}
}

func TestEvents_APublishOfNothingWakesNobody(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	e.Publish(nil)
	if got := pollEvents(e, cursor, 10*time.Millisecond); got.Cursor != cursor {
		t.Fatalf("cursor moved to %s", got.Cursor)
	}
}

func TestEvents_ACursorOlderThanTheRingAsksForAFullRecheck(t *testing.T) {
	e := NewEvents(2)
	cursor := pollEvents(e, "", 0).Cursor
	for i := range 5 {
		e.Publish([]string{fmt.Sprintf("sshs_%d", i)})
	}
	if got := pollEvents(e, cursor, time.Hour); !got.Resync {
		t.Fatalf("ring overran, got %+v", got)
	}
}

func TestEvents_ACursorFromAnotherReplicaOrGarbageAsksForAFullRecheck(t *testing.T) {
	e, other := NewEvents(8), NewEvents(8)
	for _, cursor := range []string{pollEvents(other, "", 0).Cursor, "garbage", "x.y", "1", "-1.-1", ".5"} {
		if got := pollEvents(e, cursor, time.Hour); !got.Resync || got.Cursor == cursor {
			t.Errorf("cursor %q: %+v", cursor, got)
		}
	}
}

func TestEvents_ACursorFromTheFutureAsksForAFullRecheck(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	future := cursor[:strings.LastIndex(cursor, ".")] + ".999"
	if got := pollEvents(e, future, time.Hour); !got.Resync {
		t.Fatalf("got %+v", got)
	}
}

func TestEvents_AResyncMakesEveryOlderCursorAskForAFullRecheck(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	e.Resync()
	if got := pollEvents(e, cursor, time.Hour); !got.Resync {
		t.Fatalf("got %+v", got)
	}
}

func TestEvents_AResyncWakesAWaitingPoll(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	got := make(chan Batch, 1)
	go func() { got <- pollEvents(e, cursor, time.Hour) }()
	time.Sleep(20 * time.Millisecond)
	e.Resync()
	select {
	case batch := <-got:
		if !batch.Resync {
			t.Fatalf("woken with %+v", batch)
		}
	case <-time.After(patience):
		t.Fatal("the poll was not woken")
	}
}

func TestEvents_ACancelledPollReturnsAtOnceWithItsCursor(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan Batch, 1)
	go func() { got <- e.Wait(ctx, cursor, time.Hour) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case batch := <-got:
		if batch.Cursor != cursor || len(batch.Close) != 0 || batch.Resync {
			t.Fatalf("got %+v", batch)
		}
	case <-time.After(patience):
		t.Fatal("a cancelled poll kept waiting")
	}
}

func TestEvents_ARingOfNothingStillWorks(t *testing.T) {
	e := NewEvents(0)
	cursor := pollEvents(e, "", 0).Cursor
	e.Publish([]string{"sshs_a"})
	if got := pollEvents(e, cursor, time.Hour); !slices.Equal(got.Close, []string{"sshs_a"}) {
		t.Fatalf("got %+v", got)
	}
}
