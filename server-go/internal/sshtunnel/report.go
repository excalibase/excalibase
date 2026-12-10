package sshtunnel

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

// maxReportEntries bounds each list in one report.
const maxReportEntries = 1000

// maxEventCount bounds one aggregated event: a replica's accept limits cannot
// count more failures than this from one address in one minute.
const maxEventCount = 10_000_000

// eventMaxAge and eventMaxSkew bound an event's minute: a report is sent
// within seconds, so anything older or ahead is not one.
const (
	eventMaxAge  = 24 * time.Hour
	eventMaxSkew = 2 * time.Minute
)

// ErrBadReport is a report with a malformed entry or too many.
var ErrBadReport = errors.New("ssh report: malformed entry or too many")

var (
	reportReason = regexp.MustCompile(`^[a-z_]{1,32}$`)
	// fingerprintShape is "SHA256:" and the unpadded base64 of a SHA-256.
	fingerprintShape = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
)

// Report is one batch from the bastion.
type Report struct {
	Closes []Close
	Events []AuthEvent
}

// Report records closes and auth events and says how many events the
// per-minute cap turned away. A batch with one malformed entry is refused
// whole, so nothing of it is stored.
func (s *Service) Report(ctx context.Context, report Report) (int, error) {
	if err := s.checkReport(report); err != nil {
		return 0, err
	}
	if len(report.Closes) > 0 {
		if err := s.store.CloseSessions(ctx, report.Closes); err != nil {
			return 0, fmt.Errorf("ssh report: closes: %w", err)
		}
	}
	if len(report.Events) == 0 {
		return 0, nil
	}
	events := make([]AuthEvent, len(report.Events))
	for i, event := range report.Events {
		event.At = event.At.UTC().Truncate(time.Minute)
		events[i] = event
	}
	dropped, err := s.store.RecordAuthEvents(ctx, events, s.cfg.AuthEventsPerMinute)
	if err != nil {
		return 0, fmt.Errorf("ssh report: events: %w", err)
	}
	return dropped, nil
}

func (s *Service) checkReport(report Report) error {
	if len(report.Closes) > maxReportEntries || len(report.Events) > maxReportEntries {
		return ErrBadReport
	}
	for _, c := range report.Closes {
		if !ValidSessionID(c.SessionID) || c.BytesIn < 0 || c.BytesOut < 0 || !reportReason.MatchString(c.Reason) {
			return ErrBadReport
		}
	}
	now := s.now()
	for _, event := range report.Events {
		if !validReportedEvent(event, now) {
			return ErrBadReport
		}
	}
	return nil
}

// validReportedEvent is an event the bastion may report: a failed or dropped
// connection, never a refused open, which only the control plane records, and
// never a user, which the bastion does not know.
func validReportedEvent(event AuthEvent, now time.Time) bool {
	outcome := event.Outcome == OutcomeAuthFailed || event.Outcome == OutcomePreAuthRefused
	return outcome && reportReason.MatchString(event.Reason) && event.UserID == "" &&
		validAddress(event.ClientIP) && event.Count >= 1 && event.Count <= maxEventCount &&
		!event.At.Before(now.Add(-eventMaxAge)) && !event.At.After(now.Add(eventMaxSkew)) &&
		(event.KeyID == "" || sshkeys.ValidID(event.KeyID)) &&
		(event.Fingerprint == "" || fingerprintShape.MatchString(event.Fingerprint))
}
