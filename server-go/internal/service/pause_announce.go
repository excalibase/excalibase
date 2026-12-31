package service

import (
	"context"
	"errors"
	"fmt"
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
	if err := s.markPaused(ctx, inst); err != nil {
		return err
	}
	s.announceStanding(ctx, inst.ProjectID)
	return nil
}

// finishResume records ACTIVE and then tells the engine, which holds the
// project as paused until it hears otherwise.
func (s *PauseService) finishResume(ctx context.Context, inst *domain.DatabaseInstance) error {
	if err := s.persistFrom(ctx, inst, string(domain.StatusResuming)); err != nil {
		return err
	}
	s.announceStanding(ctx, inst.ProjectID)
	return nil
}

// AnnounceRecent announces again every project recorded PAUSED within the
// window, for the catch-up after the bus reconnects: a pause announced while
// the engine was off the bus is otherwise never replayed. A resume is not
// replayed: an ACTIVE row cannot tell a project resumed a moment ago from one
// that has run for an hour, and the event would close the sockets of the latter.
// Every project is tried; the failures are returned together.
func (s *PauseService) AnnounceRecent(ctx context.Context, window time.Duration) error {
	if s.standing == nil {
		return nil
	}
	instances, err := s.instances.FindAll()
	if err != nil {
		return fmt.Errorf(listProjectsFailed, err)
	}
	since := time.Now().Add(-window)
	var failures []error
	for _, inst := range instances {
		if inst.Status != string(domain.StatusPaused) || inst.UpdatedAt == nil || inst.UpdatedAt.Time.Before(since) {
			continue
		}
		if err := s.standing.AnnounceSuspensionChange(ctx, inst.ProjectID); err != nil {
			failures = append(failures, fmt.Errorf(whatFailedFormat, inst.ProjectID, err))
		}
	}
	return errors.Join(failures...)
}
