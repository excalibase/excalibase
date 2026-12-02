package abusetriage

import (
	"context"
	"log"
	"time"
)

// notifyTimeout bounds the mail, so a slow sender cannot hold the agent's request open.
const notifyTimeout = 10 * time.Second

// Finding is all a notification may say: which review, which signal, which family. It holds no
// name, address, id of an owner or app, or value, and none of the report's free text.
type Finding struct {
	ReviewID int64
	// ReportID keys the mail, so a re-triage of the same review is a new message.
	ReportID int64
	Signal   string
	Family   string
}

// Notifier tells the owner about a high-severity finding at once.
type Notifier interface {
	HighSeverity(ctx context.Context, finding Finding) error
}

// highSeverity: a normalized report that says likely abuse with high confidence. A verdict that rests
// on a name search alone was lowered to unclear/low by Normalize, so it never qualifies.
func highSeverity(report Report) bool {
	return report.Verdict == VerdictLikelyAbuse && report.Confidence == ConfidenceHigh
}

// notify sends the mail for a report that was stored for the first time. A failed mail is logged and
// never fails the post: the report is already stored, and a retry would be a duplicate that sends nothing.
func (h *Handler) notify(ctx context.Context, reviewID int64, report Report, saved Saved) {
	if h.cfg.Notifier == nil || saved.Duplicate || !highSeverity(report) {
		return
	}
	finding := Finding{ReviewID: reviewID, ReportID: saved.ID, Signal: saved.Signal, Family: report.Family}
	ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
	defer cancel()
	if err := h.cfg.Notifier.HighSeverity(ctx, finding); err != nil {
		log.Printf("abuse triage: the high-severity mail was not sent")
	}
}
