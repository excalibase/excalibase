package sshbastion

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

const testSessionID = "sshs_0123456789abcdef0123456789abcdef"

// fakeSink records every batch it is sent; block holds each send until
// closed, and fail makes each send fail.
type fakeSink struct {
	mu      sync.Mutex
	batches [][]CloseReport
	block   chan struct{}
	fail    error
}

func (s *fakeSink) SendCloses(ctx context.Context, closes []CloseReport) error {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	s.batches = append(s.batches, append([]CloseReport(nil), closes...))
	return nil
}

func (s *fakeSink) sent() []CloseReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []CloseReport
	for _, batch := range s.batches {
		all = append(all, batch...)
	}
	return all
}

func (s *fakeSink) batchSizes() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	sizes := make([]int, len(s.batches))
	for i, batch := range s.batches {
		sizes[i] = len(batch)
	}
	return sizes
}

func sessionID(n int) string { return fmt.Sprintf("sshs_%032x", n) }

func TestAFullReportQueueDropsAndCountsInsteadOfWaiting(t *testing.T) {
	q := newReportQueue(&fakeSink{}, 2, time.Hour)
	for i := range 2 {
		if !q.enqueue(CloseReport{SessionID: sessionID(i), Reason: reasonClosed}) {
			t.Fatalf("report %d refused below the bound", i)
		}
	}
	if q.enqueue(CloseReport{SessionID: sessionID(3), Reason: reasonClosed}) {
		t.Fatal("a report past the bound was queued")
	}
	if got := q.dropped.Load(); got != 1 {
		t.Fatalf("dropped = %d, want 1", got)
	}
}

// A control plane that never answers holds one send; every report behind it
// is queued or dropped at once, never waited on.
func TestEnqueueNeverWaitsOnAStuckSink(t *testing.T) {
	sink := &fakeSink{block: make(chan struct{})}
	defer close(sink.block)
	q := newReportQueue(sink, 4, time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.run(ctx)
	done := make(chan struct{})
	go func() {
		for i := range 100 {
			q.enqueue(CloseReport{SessionID: sessionID(i), Reason: reasonClosed})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("enqueue waited on a stuck sink")
	}
	if q.dropped.Load() == 0 {
		t.Fatal("nothing was dropped with the sink stuck and the queue full")
	}
}

func TestReportsAreSentInBatchesNoLargerThanTheControlPlaneTakes(t *testing.T) {
	sink := &fakeSink{}
	q := newReportQueue(sink, maxReportBatch*3, 20*time.Millisecond)
	total := maxReportBatch*2 + 5
	for i := range total {
		q.enqueue(CloseReport{SessionID: sessionID(i), Reason: reasonClosed})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.run(ctx)
	if !eventually(func() bool { return len(sink.sent()) == total }) {
		t.Fatalf("sent %d of %d", len(sink.sent()), total)
	}
	for _, size := range sink.batchSizes() {
		if size > maxReportBatch {
			t.Fatalf("a batch of %d", size)
		}
	}
}

// What is still queued at shutdown is sent before run returns.
func TestReportQueueFlushesWhatIsLeftWhenItStops(t *testing.T) {
	sink := &fakeSink{}
	q := newReportQueue(sink, 8, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		q.run(ctx)
		close(stopped)
	}()
	q.enqueue(CloseReport{SessionID: testSessionID, BytesIn: 3, BytesOut: 4, Reason: reasonClosed})
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("run did not return")
	}
	if got := sink.sent(); len(got) != 1 || got[0].BytesIn != 3 || got[0].BytesOut != 4 {
		t.Fatalf("sent %+v", got)
	}
}

// A failed send is counted and its reports are not retried: the control
// plane's recheck closes a session whose close was lost.
func TestAFailedSendIsCounted(t *testing.T) {
	sink := &fakeSink{fail: errors.New("503")}
	q := newReportQueue(sink, 8, 5*time.Millisecond)
	q.enqueue(CloseReport{SessionID: sessionID(1), Reason: reasonClosed})
	q.enqueue(CloseReport{SessionID: sessionID(2), Reason: reasonClosed})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.run(ctx)
	if !eventually(func() bool { return q.failed.Load() == 2 }) {
		t.Fatalf("failed = %d, want 2", q.failed.Load())
	}
}

// One malformed entry makes the control plane refuse its whole batch, so the
// queue takes only entries it would accept.
func TestOnlyWellFormedReportsAreQueued(t *testing.T) {
	q := newReportQueue(&fakeSink{}, 8, time.Hour)
	bad := []CloseReport{
		{SessionID: "sess-1", Reason: reasonClosed},
		{SessionID: "", Reason: reasonClosed},
		{SessionID: testSessionID + "0", Reason: reasonClosed},
		{SessionID: testSessionID, Reason: "Closed"},
		{SessionID: testSessionID, Reason: ""},
		{SessionID: testSessionID, Reason: reasonClosed, BytesIn: -1},
		{SessionID: testSessionID, Reason: reasonClosed, BytesOut: -1},
	}
	for _, report := range bad {
		if q.enqueue(report) {
			t.Errorf("queued %+v", report)
		}
	}
	if !q.enqueue(CloseReport{SessionID: testSessionID, Reason: reasonDialFailed}) {
		t.Fatal("a well-formed report was refused")
	}
}
