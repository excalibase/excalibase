package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// StandingAnnouncer tells the engine and the auth service that a project's
// standing changed. The engine answers by closing the project's WebSockets with
// close code 4503 and reason project_unavailable, and by refusing a new
// subscription with project_paused until the project is resumed.
type StandingAnnouncer interface {
	AnnounceSuspensionChange(ctx context.Context, projectID string) error
}

// SetStandingAnnouncer announces each completed pause (EXC-293).
func (s *PauseService) SetStandingAnnouncer(a StandingAnnouncer) { s.standing = a }

// announceStanding runs once the project is recorded PAUSED. A failed
// announcement is retried in the background by the announcer and never
// undoes the pause: without it the engine closes the sockets when its next
// status check or its database connection finds the project stopped.
func (s *PauseService) announceStanding(ctx context.Context, projectID string) {
	if s.standing == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, announceTimeout)
	defer cancel()
	if err := s.standing.AnnounceSuspensionChange(ctx, projectID); err != nil {
		log.Printf("pause %s: realtime subscribers not told yet: %v", projectID, err)
	}
}

// announceTimeout bounds the one send a pause makes while it holds the lease.
const announceTimeout = 10 * time.Second

// finishPause records PAUSED and then tells the engine; an announcement that
// is not taken is the announcer's to retry and never undoes the pause.
func (s *PauseService) finishPause(ctx context.Context, inst *domain.DatabaseInstance) error {
	if err := s.markPaused(inst); err != nil {
		return err
	}
	s.announceStanding(ctx, inst.ProjectID)
	return nil
}
