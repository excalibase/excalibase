package adminconsole

import (
	"context"
	"log"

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
