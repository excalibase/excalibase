package sshbastion

import (
	"context"
	"regexp"
	"sync/atomic"
	"time"
)

// Close reasons the bastion reports. The control plane takes only
// lowercase letters and underscores, at most 32.
const (
	reasonClosed      = "closed"
	reasonIdle        = "idle"
	reasonDialFailed  = "dial_failed"
	reasonChannelCap  = "channel_cap"
	reasonBadGrant    = "bad_grant"
	reasonAcceptError = "accept_failed"
)

const (
	// maxReportBatch is the most closes the control plane takes in one report.
	maxReportBatch         = 1000
	defaultReportQueueSize = 4096
	defaultReportInterval  = 5 * time.Second
	reportSendTimeout      = 10 * time.Second
)

var (
	// sessionIDShape is the id the control plane makes; it refuses a whole
	// report that carries any other.
	sessionIDShape = regexp.MustCompile(`^sshs_[0-9a-f]{32}$`)
	reportReason   = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

// CloseReport says a session ended, or was released before it carried a
// byte, and what it carried: BytesIn from the client to the database,
// BytesOut back.
type CloseReport struct {
	SessionID string
	BytesIn   int64
	BytesOut  int64
	Reason    string
}

// ReportSink delivers closes to the control plane's /internal/ssh/report.
type ReportSink interface {
	SendCloses(ctx context.Context, closes []CloseReport) error
}

// reportQueue holds closes for the sink without ever making a forward wait:
// past its bound a report is dropped and counted. A lost close is repaired by
// the control plane's recheck, which closes rows no live tunnel holds.
type reportQueue struct {
	queue    chan CloseReport
	sink     ReportSink
	interval time.Duration
	// dropped counts reports never queued (full or malformed); failed counts
	// reports whose send failed.
	dropped atomic.Int64
	failed  atomic.Int64
}

func newReportQueue(sink ReportSink, size int, interval time.Duration) *reportQueue {
	return &reportQueue{queue: make(chan CloseReport, size), sink: sink, interval: interval}
}

func validReport(report CloseReport) bool {
	return sessionIDShape.MatchString(report.SessionID) && reportReason.MatchString(report.Reason) &&
		report.BytesIn >= 0 && report.BytesOut >= 0
}

// enqueue queues report when it is well formed and there is room, and never waits.
func (q *reportQueue) enqueue(report CloseReport) bool {
	if !validReport(report) {
		q.dropped.Add(1)
		return false
	}
	select {
	case q.queue <- report:
		return true
	default:
		q.dropped.Add(1)
		return false
	}
}

// run sends what is queued every interval, in batches the control plane
// takes, until ctx ends; then it sends what is left once.
func (q *reportQueue) run(ctx context.Context) {
	ticker := time.NewTicker(q.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			q.drain(ctx)
		case <-ctx.Done():
			q.drain(context.WithoutCancel(ctx))
			return
		}
	}
}

// drain sends everything queued when it started, one batch at a time.
func (q *reportQueue) drain(ctx context.Context) {
	for pending := len(q.queue); pending > 0; {
		batch := make([]CloseReport, 0, min(pending, maxReportBatch))
		for len(batch) < cap(batch) {
			batch = append(batch, <-q.queue)
		}
		pending -= len(batch)
		q.send(ctx, batch)
	}
}

func (q *reportQueue) send(ctx context.Context, batch []CloseReport) {
	sendCtx, cancel := context.WithTimeout(ctx, reportSendTimeout)
	defer cancel()
	if q.sink.SendCloses(sendCtx, batch) != nil {
		q.failed.Add(int64(len(batch)))
	}
}
