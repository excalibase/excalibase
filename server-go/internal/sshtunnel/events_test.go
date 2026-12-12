package sshtunnel

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

const patience = 5 * time.Second

// memLog is the closure log in memory: every record commits at once under the next transaction number,
// so the watermark is the next number. The watermark with transactions still open is the database's
// part and is tested against Postgres.
type memLog struct {
	mu        sync.Mutex
	next      uint64
	rows      []memClosure
	reads     int
	readErr   error
	recordErr error
	// failResyncs is how many resyncs fail before the database answers again.
	failResyncs int
}

type memClosure struct {
	xid    uint64
	ids    []string
	reason string
	resync bool
}

func newMemLog() *memLog { return &memLog{next: 100} }

func (m *memLog) RecordClosures(_ context.Context, ids []string, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.recordErr != nil {
		return m.recordErr
	}
	m.rows = append(m.rows, memClosure{xid: m.next, ids: slices.Clone(ids), reason: reason})
	m.next++
	return nil
}

func (m *memLog) RecordResync(ctx context.Context, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failResyncs > 0 {
		m.failResyncs--
		return errors.New("db down")
	}
	if m.failResyncs < 0 {
		return errors.New("db down for good")
	}
	m.rows = append(m.rows, memClosure{xid: m.next, reason: reason, resync: true})
	m.next++
	return nil
}

func (m *memLog) ClosuresAfter(_ context.Context, after string) (Batch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	if m.readErr != nil {
		return Batch{}, m.readErr
	}
	from, err := strconv.ParseUint(after, 10, 64)
	batch := Batch{Cursor: strconv.FormatUint(m.next, 10), Resync: err != nil || from > m.next}
	for _, row := range m.rows {
		if row.xid >= from && row.xid < m.next {
			batch.Resync = batch.Resync || row.resync
			batch.Close = append(batch.Close, row.ids...)
		}
	}
	return batch, nil
}

func (m *memLog) reasons() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, row := range m.rows {
		out = append(out, row.reason)
	}
	return out
}

func (m *memLog) readCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads
}

func pollEvents(e *Events, after string, maxWait time.Duration) Batch {
	batch, err := e.Wait(context.Background(), after, maxWait)
	if err != nil {
		panic(err)
	}
	return batch
}

func cursorNow(e *Events) string { return pollEvents(e, "", 0).Cursor }

func TestEvents_AFirstPollHasNoBaselineSoItAsksForAFullRecheck(t *testing.T) {
	e := NewEvents(newMemLog(), time.Hour)
	got := pollEvents(e, "", time.Hour)
	if !got.Resync || got.Cursor != "100" || len(got.Close) != 0 {
		t.Fatalf("first poll %+v", got)
	}
}

func TestEvents_AClosureAlreadyRecordedIsAnsweredAtOnce(t *testing.T) {
	log := newMemLog()
	e := NewEvents(log, time.Hour)
	cursor := cursorNow(e)
	noErr(t, log.RecordClosures(context.Background(), []string{"sshs_a"}, "key_revoked"))
	got := pollEvents(e, cursor, time.Hour)
	if !slices.Equal(got.Close, []string{"sshs_a"}) || got.Resync || got.Cursor != "101" {
		t.Fatalf("got %+v", got)
	}
	if again := pollEvents(e, got.Cursor, 10*time.Millisecond); len(again.Close) != 0 || again.Resync {
		t.Fatalf("served twice: %+v", again)
	}
}

func TestEvents_AnIdlePollTimesOutEmptyWithTheLatestCursor(t *testing.T) {
	log := newMemLog()
	e := NewEvents(log, 5*time.Millisecond)
	cursor := cursorNow(e)
	start := time.Now()
	got := pollEvents(e, cursor, 40*time.Millisecond)
	if got.Resync || len(got.Close) != 0 || got.Cursor != cursor {
		t.Fatalf("idle poll %+v, cursor was %s", got, cursor)
	}
	if time.Since(start) < 35*time.Millisecond {
		t.Fatal("returned before the wait ended")
	}
}

// A hint wakes a waiting poll at once, long before its next look of its own.
func TestEvents_AHintWakesAWaitingPollAtOnce(t *testing.T) {
	log := newMemLog()
	e := NewEvents(log, time.Hour)
	cursor := cursorNow(e)
	got := make(chan Batch, 1)
	go func() { got <- pollEvents(e, cursor, time.Hour) }()
	waitForReads(t, log, 2)
	noErr(t, log.RecordClosures(context.Background(), []string{"sshs_a", "sshs_b"}, "key_revoked"))
	e.Hint()
	select {
	case batch := <-got:
		if !slices.Equal(batch.Close, []string{"sshs_a", "sshs_b"}) || batch.Resync {
			t.Fatalf("woken with %+v", batch)
		}
	case <-time.After(patience):
		t.Fatal("the poll was not woken")
	}
}

// Correctness never rests on the notification: with no hint at all, the poll looks again on its own.
func TestEvents_WithoutAHintAPollStillFindsTheClosureOnItsNextLook(t *testing.T) {
	log := newMemLog()
	e := NewEvents(log, 10*time.Millisecond)
	cursor := cursorNow(e)
	got := make(chan Batch, 1)
	go func() { got <- pollEvents(e, cursor, time.Hour) }()
	waitForReads(t, log, 2)
	noErr(t, log.RecordClosures(context.Background(), []string{"sshs_a"}, "key_revoked"))
	select {
	case batch := <-got:
		if !slices.Equal(batch.Close, []string{"sshs_a"}) {
			t.Fatalf("got %+v", batch)
		}
	case <-time.After(patience):
		t.Fatal("without a hint the closure was never found")
	}
}

func TestEvents_EveryWaitingPollGetsTheClosures(t *testing.T) {
	log := newMemLog()
	e := NewEvents(log, time.Hour)
	cursor := cursorNow(e)
	var wg sync.WaitGroup
	results := make([]Batch, 3)
	for i := range results {
		wg.Go(func() { results[i] = pollEvents(e, cursor, time.Hour) })
	}
	waitForReads(t, log, 4)
	noErr(t, log.RecordClosures(context.Background(), []string{"sshs_a"}, "key_revoked"))
	e.Hint()
	wg.Wait()
	for i, batch := range results {
		if !slices.Equal(batch.Close, []string{"sshs_a"}) {
			t.Errorf("poller %d got %+v", i, batch)
		}
	}
}

// Two replicas read the same log, so a poll that moves between them neither resyncs nor loses a closure.
func TestEvents_APollMovingBetweenTwoReplicasNeitherResyncsNorLosesAClosure(t *testing.T) {
	log := newMemLog()
	first, second := NewEvents(log, time.Hour), NewEvents(log, time.Hour)
	cursor := cursorNow(first)
	noErr(t, log.RecordClosures(context.Background(), []string{"sshs_a"}, "key_revoked"))
	got := pollEvents(first, cursor, time.Hour)
	if !slices.Equal(got.Close, []string{"sshs_a"}) || got.Resync {
		t.Fatalf("first replica: %+v", got)
	}
	noErr(t, log.RecordClosures(context.Background(), []string{"sshs_b"}, "key_revoked"))
	moved := pollEvents(second, got.Cursor, time.Hour)
	if !slices.Equal(moved.Close, []string{"sshs_b"}) || moved.Resync {
		t.Fatalf("second replica: %+v", moved)
	}
}

func TestEvents_ARecordedResyncAsksEveryOlderCursorForAFullRecheck(t *testing.T) {
	log := newMemLog()
	e := NewEvents(log, time.Hour)
	cursor := cursorNow(e)
	noErr(t, log.RecordResync(context.Background(), "listening"))
	got := pollEvents(e, cursor, time.Hour)
	if !got.Resync || got.Cursor == cursor {
		t.Fatalf("got %+v", got)
	}
	if next := pollEvents(e, got.Cursor, 10*time.Millisecond); next.Resync {
		t.Fatalf("the cursor a resync hands out resynced again: %+v", next)
	}
}

// A database that cannot answer is an error, never an invented cursor.
func TestEvents_AReadThatFailsIsAnErrorNotACursor(t *testing.T) {
	log := newMemLog()
	log.readErr = errors.New("db down")
	batch, err := NewEvents(log, time.Hour).Wait(context.Background(), "100", time.Hour)
	if err == nil || batch.Cursor != "" {
		t.Fatalf("got %+v, %v", batch, err)
	}
}

func TestEvents_ACancelledPollReturnsAtOnceWithItsCursor(t *testing.T) {
	log := newMemLog()
	e := NewEvents(log, time.Hour)
	cursor := cursorNow(e)
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan Batch, 1)
	go func() {
		batch, _ := e.Wait(ctx, cursor, time.Hour)
		got <- batch
	}()
	waitForReads(t, log, 2)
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

// waitForReads waits until the log was read n times: the poll has looked and is waiting.
func waitForReads(t *testing.T, log *memLog, n int) {
	t.Helper()
	deadline := time.Now().Add(patience)
	for log.readCount() < n {
		if time.Now().After(deadline) {
			t.Fatalf("the log was read %d times, want %d", log.readCount(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
