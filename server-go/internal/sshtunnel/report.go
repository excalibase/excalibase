package sshtunnel

import (
	"context"
	"errors"
	"fmt"
	"log"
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
	s.observeFailures(ctx, report.Events)
	if err := s.suspendChurning(ctx, report.Events); err != nil {
		return 0, err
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

// suspendChurning holds each key a bastion suspended for churn, so every
// replica refuses it until the suspension ends, not only the one that saw it.
// It runs from the event's minute, capped at now, so a resent event writes
// the same end and never starts the suspension over. A write that fails fails
// the report: the suspension is a limit, not a hint. It runs after the
// failures are counted, as the bastion resends only the churn events.
func (s *Service) suspendChurning(ctx context.Context, events []AuthEvent) error {
	now := s.now()
	untils := map[string]time.Time{}
	for _, event := range events {
		if event.Outcome != OutcomeKeyChurn {
			continue
		}
		from := event.At
		if from.After(now) {
			from = now
		}
		until := from.Add(s.cfg.ChurnSuspension)
		if until.After(untils[event.KeyID]) {
			untils[event.KeyID] = until
		}
	}
	if len(untils) == 0 {
		return nil
	}
	if err := s.store.SuspendKeys(ctx, untils); err != nil {
		return fmt.Errorf("ssh report: suspend churning keys: %w", err)
	}
	return nil
}

// observeFailures hands the failed logins to the guard before the events are
// stored, so the per-minute cap on stored rows never hides a flood from it. A
// guard that fails is logged and the report still stored: bans are a layer on
// top, and the accept limits hold without them. The whole observation ends
// after EdgeCountTimeout, so a stuck count never holds back the suspension
// write that follows; judging alone is cut off sooner, after
// EdgeObserveTimeout, and a count that finished lets the next report judge an
// address this one did not reach.
func (s *Service) observeFailures(ctx context.Context, events []AuthEvent) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.EdgeCountTimeout)
	defer cancel()
	result, err := s.guard.Observe(ctx, events, s.cfg.EdgeObserveTimeout)
	if err != nil {
		log.Printf("ERROR: ssh report: edge bans: %v", err)
		return
	}
	if result.Placed > 0 {
		log.Printf("ssh report: banned %d source addresses from the bastion after failed logins", result.Placed)
	}
}

// validReportedEvent is an event the bastion may report: a failed or dropped
// connection, or a key it suspended for churn, which names that key; never a
// refused open, which only the control plane records, and never a user, which
// the bastion does not know.
func validReportedEvent(event AuthEvent, now time.Time) bool {
	outcome := event.Outcome == OutcomeAuthFailed || event.Outcome == OutcomePreAuthRefused ||
		(event.Outcome == OutcomeKeyChurn && event.KeyID != "")
	return outcome && reportReason.MatchString(event.Reason) && event.UserID == "" &&
		validAddress(event.ClientIP) && event.Count >= 1 && event.Count <= maxEventCount &&
		!event.At.Before(now.Add(-eventMaxAge)) && !event.At.After(now.Add(eventMaxSkew)) &&
		(event.KeyID == "" || sshkeys.ValidID(event.KeyID)) &&
		(event.Fingerprint == "" || fingerprintShape.MatchString(event.Fingerprint))
}
