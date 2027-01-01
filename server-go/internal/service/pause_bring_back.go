package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func (s *PauseService) failResume(ctx context.Context, inst *domain.DatabaseInstance, step string, cause error) error {
	if errors.Is(cause, storage.ErrProjectDeleting) {
		return cause
	}
	log.Printf("resume %s stopped at %s: %v", inst.ProjectID, step, cause)
	inst.CurrentStep = step
	clientErr := ErrResumeRetrying
	inst.FailureReason = clientErr.Error()
	if err := s.persistFrom(ctx, inst, string(domain.StatusResuming)); err != nil {
		return err
	}
	return clientErr
}

// refuseResume leaves a project whose database has no data to start from paused, saying why; a retry
// would find the same.
func (s *PauseService) refuseResume(ctx context.Context, inst, before *domain.DatabaseInstance, why error) error {
	log.Printf("resume %s refused: %v", inst.ProjectID, why)
	inst.Status, inst.CurrentStep, inst.FailureReason = "PAUSED", "", why.Error()
	// A deletion the resume took back stands: nothing was resumed (takeDeletionBack).
	inst.PauseReason, inst.DeletionScheduledAt, inst.DeletionDeleteBackups = before.PauseReason, before.DeletionScheduledAt, before.DeletionDeleteBackups
	if err := s.persistFrom(ctx, inst, string(domain.StatusResuming)); err != nil {
		return err
	}
	return why
}

// refuseResumeAndTell is refuseResume for a database with no data, bringing back the sites and functions when the
// deletion that had taken them offline is gone for good.
func (s *PauseService) refuseResumeAndTell(ctx context.Context, inst, before *domain.DatabaseInstance, gone bool) error {
	err := s.refuseResume(ctx, inst, before, domain.ErrDatabaseDataGone)
	if gone {
		s.tellDeletionDropped(ctx, inst.ProjectID)
	}
	return err
}

// StartResumeDroppingDeletion is StartResume for a deletion that no longer stands, its account deletion having
// been cancelled: a refused resume does not give it back.
func (s *PauseService) StartResumeDroppingDeletion(ctx context.Context, projectID string, done func(error)) (bool, error) {
	return s.startResume(ctx, projectID, done, true)
}

func (s *PauseService) startResume(ctx context.Context, projectID string, done func(error), dropped bool) (bool, error) {
	return s.startInTurn(ctx, projectID, done, func(ctx context.Context) (begunRun, error) {
		return s.beginResume(ctx, projectID, nil, dropped)
	})
}

// resumeOperation is what a resume names as it takes the lease. One that drops a deletion is a delete taken back: it goes
// past an open job, for RESUMING is newer than the word of that job.
func resumeOperation(dropped bool) ProjectOperation {
	if dropped {
		return OperationDeletionBack
	}
	return OperationResume
}

// givenBackIfRefused is what a refused resume puts back: the row as it was, without a deletion already dropped.
func givenBackIfRefused(asked domain.DatabaseInstance, dropped bool) domain.DatabaseInstance {
	if dropped {
		takeDeletionBack(&asked)
		asked.PauseReason = ""
	}
	return asked
}

// databaseReturner is a pauser that can set a removed database up again over its data (EXC-1273). It
// answers the new container, or "" when there was nothing to bring back.
type databaseReturner interface {
	BringBack(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig) (string, error)
}

// SetDatabaseReturnPlans lets a resume size a database it has to set up again.
func (s *PauseService) SetDatabaseReturnPlans(plans RestorePlanSource) { s.returnPlans = plans }

// bringBack records the database the pauser set up again in place of a removed one.
func (s *PauseService) bringBack(ctx context.Context, pauser provisioner.Pauser, inst *domain.DatabaseInstance) (bool, error) {
	returner, ok := pauser.(databaseReturner)
	if !ok || s.returnPlans == nil {
		return false, nil
	}
	plan, err := s.returnPlans.RestorePlan(ctx, inst)
	if err != nil {
		return false, fmt.Errorf("plan of %s: %w", inst.ProjectID, err)
	}
	id, err := returner.BringBack(ctx, inst, plan.Config)
	if err != nil || id == "" {
		return false, err
	}
	log.Printf("resume %s: its database container had been removed; set up again over the data volume", inst.ProjectID)
	// Not recorded without the lease: the next resume adopts the container.
	inst.Namespace = id
	return true, s.persist(ctx, inst)
}

// backUpBroughtBack takes a new base backup: WAL the removed container had not shipped is gone, so a
// restore cannot replay past that point from an older backup.
func (s *PauseService) backUpBroughtBack(ctx context.Context, projectID string) {
	configured, err := s.backups.BackupsConfigured(projectID)
	if err == nil && configured {
		_, err = s.backups.TriggerManualBackup(ctx, projectID)
	}
	if err != nil {
		log.Printf("resume %s: the backup after setting the database up again was not taken; take one by hand: %v", projectID, err)
	}
}

// resumeBringingBack is runResume over a database that is first set up again when it was removed.
func (s *PauseService) resumeBringingBack(ctx context.Context, pauser provisioner.Pauser, inst *domain.DatabaseInstance) (bool, string, error) {
	brought, err := s.bringBack(ctx, pauser, inst)
	if err != nil {
		return false, resumeStepStartWorkload, err
	}
	step, err := s.runResume(ctx, pauser, inst)
	return brought, step, err
}

func (s *PauseService) finishBroughtBack(ctx context.Context, inst *domain.DatabaseInstance, brought bool) error {
	if err := s.finishResume(ctx, inst); err != nil {
		return err
	}
	if brought {
		s.backUpBroughtBack(ctx, inst.ProjectID)
	}
	return nil
}

// finishAdmittedResume starts what an admitted resume recorded as RESUMING and writes how it ended.
func (s *PauseService) finishAdmittedResume(ctx context.Context, pauser provisioner.Pauser, inst, asked *domain.DatabaseInstance, kept, dropped bool) error {
	brought, step, err := s.resumeBringingBack(ctx, pauser, inst)
	if errors.Is(err, errLeaseLost) || leaseLost(ctx) != nil {
		return errLeaseLost
	}
	if errors.Is(err, domain.ErrDatabaseDataGone) {
		return s.refuseResumeAndTell(ctx, inst, asked, kept && dropped)
	}
	// Told once the resume is known to go on: a refused one gives the deletion back.
	if kept {
		s.tellDeletionDropped(ctx, inst.ProjectID)
		if leaseLost(ctx) != nil {
			return errLeaseLost
		}
	}
	if err != nil {
		return s.failResume(ctx, inst, step, err)
	}
	inst.Status = string(domain.StatusActive)
	inst.PauseReason = ""
	inst.CurrentStep = ""
	inst.FailureReason = ""
	clearPauseRetryBackoff(inst)
	inst.LastActiveAt = &domain.FlexTime{Time: time.Now()}
	return s.finishBroughtBack(ctx, inst, brought)
}
