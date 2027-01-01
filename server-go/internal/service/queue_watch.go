package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	queueMetric       = "queue."
	queueOlderMetric  = queueMetric + "older"
	queueNoteMetric   = queueMetric + "note"
	queueNoteAnswers  = 20 * time.Second
	queueNotKnownFor  = 5
	queueWatchEvery   = time.Minute
	queueOpenTooLong  = time.Hour
	queueWatchPassFor = 50 * time.Second
)

// queueTroubleTexts are what staff read; the project's id follows the metric's last colon.
var queueTroubleTexts = map[string]string{
	"stuck":      "A job of project %s has not moved for an hour. Look at it in the queue; it is tried again by itself.",
	"held":       "Staff hold the job of project %s for more than an hour now. Nothing happens to it until somebody lets it go in the queue.",
	"deaths":     "Three servers stopped while they worked on project %s. Its job is tried once an hour; look at it in the queue.",
	"taken_back": "A job of project %s ended early: the project was changed beside it. What it had done is in the audit log; look whether something is left.",
}

// QueueTable is what the watch reads and tidies up.
type QueueTable interface {
	EndTakenBack(ctx context.Context) error
	QueueTroubles(ctx context.Context, than time.Duration) ([]storage.QueueTrouble, error)
}

// QueueWatch tells staff about the queue: once for each trouble, and again when it is over. What was told stands in the table
// of alerts, so neither a restart nor another server tells it twice.
type QueueWatch struct {
	Table    QueueTable
	Older    RemovalGate
	Alerts   *AlertingService
	Notifier AlertNotifier
	unknown  int // passes in a row in which nobody could say whether our database is older
	Leader   interface {
		IsLeader(ctx context.Context) (bool, error)
		Close(ctx context.Context) error
	}
}

// Run makes a pass every minute until ctx ends; one of the servers does it.
func (w *QueueWatch) Run(ctx context.Context) {
	ticker := time.NewTicker(queueWatchEvery)
	defer ticker.Stop()
	defer func() {
		// A server that stops hands the watch over, or nobody would tell staff until its session is gone.
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = w.Leader.Close(closeCtx)
	}()
	for {
		if err := w.pass(ctx); err != nil && ctx.Err() == nil {
			log.Printf("ERROR: watch of the queue: %s", logsafe.Note(err.Error()))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *QueueWatch) pass(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, queueWatchPassFor)
	defer cancel()
	if leads, err := w.Leader.IsLeader(ctx); err != nil || !leads {
		return err
	}
	if err := w.Table.EndTakenBack(ctx); err != nil {
		return err
	}
	open, err := w.Alerts.OpenPlatformMetrics(ctx)
	if err != nil {
		return err
	}
	// Not known is neither: the alert of "older" stays as it is, and the rest is told all the same.
	// A note that does not even answer leaves time to tell staff in this same pass.
	askCtx, asked := context.WithTimeout(ctx, queueNoteAnswers)
	older, notKnown := w.Older(askCtx)
	asked()
	if w.unknown++; notKnown == nil {
		w.unknown = 0
	}
	if w.unknown == 0 || w.unknown >= queueNotKnownFor {
		w.tell(ctx, open, queueNoteMetric, w.unknown > 0, "The queue's note outside our database cannot be read. Every delete and restore is refused and no job begins until it can.")
	}
	if notKnown == nil {
		w.tell(ctx, open, queueOlderMetric, older, "Our own database is older than the work done outside it. Deletes, restores and all jobs from before wait until staff have looked at the queue and let it go on.")
	}
	troubles, err := w.Table.QueueTroubles(ctx, queueOpenTooLong)
	if err != nil {
		return err
	}
	now := map[string]bool{queueOlderMetric: true, queueNoteMetric: true}
	for _, trouble := range troubles {
		metric := queueMetric + trouble.What + ":" + trouble.ProjectID
		now[metric] = true
		w.tell(ctx, open, metric, true, fmt.Sprintf(queueTroubleTexts[trouble.What], trouble.ProjectID))
	}
	for metric := range open {
		if strings.HasPrefix(metric, queueMetric) && !now[metric] {
			w.tell(ctx, open, metric, false, "")
		}
	}
	return notKnown
}

// tell writes only what changed, so a long list of old troubles costs nothing.
func (w *QueueWatch) tell(ctx context.Context, open map[string]bool, metric string, breached bool, message string) {
	if open[metric] == breached {
		return
	}
	change := w.Alerts.Track("", metric, breached, func() domain.Alert {
		return domain.Alert{ID: fmt.Sprintf("%s-%d", metric, w.Alerts.now().UnixNano()), Severity: alertSeverityCritical, Message: message}
	})
	if w.Notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		w.Notifier.Notify(ctx, change)
	}
}
