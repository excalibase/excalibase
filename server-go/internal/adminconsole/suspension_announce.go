package adminconsole

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// announceStepName labels an announcement that could not be sent, in the
// ServingFailed list the admin reads.
const announceStepName = "announce"

// ProjectAnnouncer tells the services that cache a project's state (the engine
// and the auth service) that its owner was suspended or unsuspended, so they
// forget what they hold and ask again (EXC-845). A nil error means the
// announcement reached the bus, or will be retried until it does.
type ProjectAnnouncer interface {
	AnnounceSuspensionChange(ctx context.Context, projectID string) error
}

// SetAnnouncer wires the announcement a suspend and an unsuspend send for every project of the account.
func (s *SuspensionService) SetAnnouncer(announcer ProjectAnnouncer) { s.announcer = announcer }

// announce runs right after the suspension is written, ahead of the slow work
// of stopping apps, so the cached copies are refused as soon as possible. The
// guards' caches are dropped first: the re-read the announcement causes must
// not meet an answer cached before the change. A failure is reported, never a
// reason to undo the suspension or to skip the other projects.
func (s *SuspensionService) announce(ctx context.Context, userID, verb string) []ServingFailure {
	if s.announcer == nil {
		return nil
	}
	orgguard.Invalidate()
	return s.announceProjects(ctx, userID, verb)
}

func (s *SuspensionService) announceProjects(ctx context.Context, userID, verb string) []ServingFailure {
	projects, err := s.store.OwnedProjects(ctx, userID)
	if err != nil {
		log.Printf("ERROR: suspension %s: list the projects of %s to announce: %v", verb, userID, err)
		return []ServingFailure{{Step: "list projects", Reason: err.Error()}}
	}
	var failed []ServingFailure
	for _, projectID := range projects {
		if err := s.announcer.AnnounceSuspensionChange(ctx, projectID); err != nil {
			log.Printf("ERROR: suspension %s: announce %s: %v", verb, projectID, err)
			failed = append(failed, ServingFailure{ProjectID: projectID, Step: announceStepName, Reason: err.Error()})
		}
	}
	return failed
}

// SuspensionHistory lists the accounts whose suspension changed since a time:
// suspended, or unsuspended (the unsuspend removes the suspension row, so the
// audit trail is read too).
type SuspensionHistory interface {
	RecentSuspensionChanges(ctx context.Context, since time.Time) ([]string, error)
}

// SetHistory wires the record AnnounceRecent reads.
func (s *SuspensionService) SetHistory(history SuspensionHistory) { s.history = history }

// AnnounceRecent announces again every project of an account whose suspension
// changed within the window. It runs when the bus connects and after every
// reconnect: an event published while a subscriber was off the bus is gone, and
// this closes that gap. The first failure to read is returned; announcement
// failures are returned together, after every project was tried.
func (s *SuspensionService) AnnounceRecent(ctx context.Context, window time.Duration) error {
	if s.announcer == nil || s.history == nil {
		return nil
	}
	users, err := s.history.RecentSuspensionChanges(ctx, s.now().Add(-window))
	if err != nil {
		return fmt.Errorf("read recent suspension changes: %w", err)
	}
	orgguard.Invalidate()
	var failures []error
	for _, userID := range users {
		for _, failure := range s.announceProjects(ctx, userID, "catch-up") {
			failures = append(failures, fmt.Errorf("%s %s: %s", failure.Step, failure.ProjectID, failure.Reason))
		}
	}
	return errors.Join(failures...)
}
