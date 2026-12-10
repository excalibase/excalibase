package sshtunnel

import (
	"context"
	"fmt"
	"slices"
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
	e.Publish(1, []string{"sshs_a", "sshs_b"})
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
	e.Publish(1, []string{"sshs_a"})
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
	e.Publish(1, []string{"sshs_a"})
	e.Publish(1, []string{"sshs_a", "sshs_b"})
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
	e.Publish(1, nil)
	if got := pollEvents(e, cursor, 10*time.Millisecond); got.Resync || len(got.Close) != 0 {
		t.Fatalf("a change that closed nothing woke a poll: %+v", got)
	}
}

func TestEvents_ACursorOlderThanTheRingAsksForAFullRecheck(t *testing.T) {
	e := NewEvents(2)
	cursor := pollEvents(e, "", 0).Cursor
	for i := range 5 {
		e.Publish(uint64(i+1), []string{fmt.Sprintf("sshs_%d", i)})
	}
	if got := pollEvents(e, cursor, time.Hour); !got.Resync {
		t.Fatalf("ring overran, got %+v", got)
	}
}

func TestEvents_AGarbageCursorAsksForAFullRecheck(t *testing.T) {
	e := NewEvents(8)
	for _, cursor := range []string{"garbage", "x.y", "-1", "a1b2c3d4e5f6.7", "1.5", "1e3"} {
		if got := pollEvents(e, cursor, time.Hour); !got.Resync || got.Cursor == cursor {
			t.Errorf("cursor %q: %+v", cursor, got)
		}
	}
}

// A cursor ahead of this replica came from a replica that heard a change first: wait for it, do not resync.
func TestEvents_ACursorAheadOfThisReplicaWaitsInsteadOfAskingForARecheck(t *testing.T) {
	e := NewEvents(8)
	start := time.Now()
	got := pollEvents(e, "999", 30*time.Millisecond)
	if got.Resync || len(got.Close) != 0 || time.Since(start) < 25*time.Millisecond {
		t.Fatalf("got %+v after %v", got, time.Since(start))
	}
}

// Two replicas hear the same changes under the same numbers, so a poll that moves between them
// neither resyncs nor loses a closure.
func TestEvents_APollMovingBetweenTwoReplicasNeitherResyncsNorLosesAClosure(t *testing.T) {
	first, second := NewEvents(8), NewEvents(8)
	first.Resync(10)
	second.Resync(10)
	cursor := pollEvents(first, "", 0).Cursor

	first.Publish(11, []string{"sshs_a"})
	second.Publish(11, nil)
	got := pollEvents(first, cursor, time.Hour)
	if !slices.Equal(got.Close, []string{"sshs_a"}) || got.Resync {
		t.Fatalf("first replica: %+v", got)
	}
	cursor = got.Cursor

	moved := pollEvents(second, cursor, 20*time.Millisecond)
	if moved.Resync || len(moved.Close) != 0 {
		t.Fatalf("a poll moved to the second replica: %+v", moved)
	}
	cursor = moved.Cursor

	first.Publish(12, nil)
	second.Publish(12, []string{"sshs_b"})
	got = pollEvents(second, cursor, time.Hour)
	if !slices.Equal(got.Close, []string{"sshs_b"}) || got.Resync {
		t.Fatalf("second replica: %+v", got)
	}
	if back := pollEvents(first, got.Cursor, 20*time.Millisecond); back.Resync || len(back.Close) != 0 {
		t.Fatalf("a poll moved back to the first replica: %+v", back)
	}
}

func TestEvents_AResyncMakesEveryOlderCursorAskForAFullRecheck(t *testing.T) {
	e := NewEvents(8)
	e.Publish(4, []string{"sshs_a"})
	cursor := pollEvents(e, "", 0).Cursor
	e.Resync(5)
	if got := pollEvents(e, cursor, time.Hour); !got.Resync || got.Cursor != "5" {
		t.Fatalf("got %+v", got)
	}
	if got := pollEvents(e, "5", 10*time.Millisecond); got.Resync {
		t.Fatalf("the cursor a resync hands out resynced again: %+v", got)
	}
}

func TestEvents_AResyncWakesAWaitingPoll(t *testing.T) {
	e := NewEvents(8)
	cursor := pollEvents(e, "", 0).Cursor
	got := make(chan Batch, 1)
	go func() { got <- pollEvents(e, cursor, time.Hour) }()
	time.Sleep(20 * time.Millisecond)
	e.Resync(1)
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
	e.Publish(1, []string{"sshs_a"})
	if got := pollEvents(e, cursor, time.Hour); !slices.Equal(got.Close, []string{"sshs_a"}) {
		t.Fatalf("got %+v", got)
	}
}
