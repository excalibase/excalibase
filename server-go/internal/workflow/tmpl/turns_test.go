package tmpl

import (
	"context"
	"errors"
	"testing"
	"time"
)

// queued starts a waiter and returns once it stands in line.
func queued(t *testing.T, q *turns, project string, got chan<- string) {
	t.Helper()
	before := q.waiters()
	go func() {
		if q.acquire(context.Background(), project) == nil {
			got <- project
		}
	}()
	for deadline := time.Now().Add(5 * time.Second); q.waiters() == before; {
		if time.Now().After(deadline) {
			t.Fatal("never queued")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestTurns_EveryWaitingProjectGetsOneInARound(t *testing.T) {
	q := newTurns(1)
	if err := q.acquire(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 8)
	for _, project := range []string{"a", "a", "a", "a", "b", "c", "b"} {
		queued(t, q, project, got)
	}
	order, holder := "", "a"
	for range 7 {
		q.release(holder)
		holder = <-got
		order += holder
	}
	if order != "abcabaa" {
		t.Fatalf("got %s", order)
	}
	q.release(holder)
	if err := q.acquire(context.Background(), "d"); err != nil {
		t.Fatal("the slot was lost:", err)
	}
}

func TestTurns_AWaiterThatGivesUpLeavesTheLine(t *testing.T) {
	q := newTurns(1)
	_ = q.acquire(context.Background(), "a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := q.acquire(ctx, "b"); !errors.Is(err, context.Canceled) || q.waiters() != 0 {
		t.Fatal(err, q.waiters())
	}
	q.release("a")
	if err := q.acquire(context.Background(), "c"); err != nil {
		t.Fatal(err)
	}
}

func TestTurns_OneAtATimePerProject(t *testing.T) {
	q := newTurns(2)
	_ = q.acquire(context.Background(), "a")
	got := make(chan string, 2)
	queued(t, q, "a", got) // a slot is free, but a already holds one
	if err := q.acquire(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	q.release("b")
	if q.waiters() != 1 {
		t.Fatal("a got a second slot")
	}
	q.release("a")
	if <-got != "a" {
		t.Fatal("a was not served")
	}
}
