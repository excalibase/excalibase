package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// PromotionState is where a read replica's promotion stands.
type PromotionState string

const (
	// PromotionPending is a promotion that was asked for and that no process is running now: its process died, and
	// the next start of the platform resumes it, or another ask does.
	PromotionPending PromotionState = "pending"
	PromotionRunning PromotionState = "running"
	PromotionDone    PromotionState = "done"
	PromotionFailed  PromotionState = "failed"
)

// ErrNoPromotion answers a status request for a replica nobody asked to promote, or whose last promotion left no
// record.
var ErrNoPromotion = errors.New("no promotion of this read replica was asked for")

// ReplicaPromotion is what a caller learns of a promotion. Message is a customer-safe sentence, set only on a
// failed one; the cause is in the log.
type ReplicaPromotion struct {
	ReplicaID string
	State     PromotionState
	Message   string
}

// promotedStep is what the row of a finished promotion keeps in its step column, so the status of that replica
// still reads "done" from the source it came from, after the row names no source.
func promotedStep(sourceID string) string { return "promoted from " + sourceID }

// StartReadReplicaPromotion claims a replica's promotion and runs it in the background (EXC-956). Every refusal
// that PromoteReadReplica makes comes back here, before anything is changed. The run holds the replica's lease to
// its end, on a context the caller cannot cancel; finished, when set, is told how it ended. Asking again while it
// runs answers the run that is going.
func (s *ProvisioningService) StartReadReplicaPromotion(ctx context.Context, sourceID, replicaID string, finished func(error)) (*ReplicaPromotion, error) {
	prepared, err := s.preparePromotion(ctx, sourceID, replicaID)
	if errors.Is(err, ErrProjectOperationRunning) {
		if status, found := s.runningPromotion(ctx, sourceID, replicaID); found {
			return status, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if err := s.recordPromotionStart(prepared.replica); err != nil {
		prepared.release()
		return nil, err
	}
	go s.runPromotion(context.WithoutCancel(ctx), prepared, finished)
	return &ReplicaPromotion{ReplicaID: replicaID, State: PromotionRunning}, nil
}

// runningPromotion is the status of a promotion another call holds the lease of.
func (s *ProvisioningService) runningPromotion(ctx context.Context, sourceID, replicaID string) (*ReplicaPromotion, bool) {
	status, err := s.ReadReplicaPromotion(ctx, sourceID, replicaID)
	if err != nil || status.State != PromotionRunning {
		return nil, false
	}
	return status, true
}

// runPromotion ends a prepared promotion and writes how it ended on the row.
func (s *ProvisioningService) runPromotion(ctx context.Context, prepared *preparedPromotion, finished func(error)) {
	defer prepared.release()
	err := s.completeRecovering(ctx, prepared)
	replicaID := prepared.replica.ProjectID
	if err != nil {
		log.Printf("ERROR: promote replica %s: %v", replicaID, err)
		s.recordPromotionFailure(replicaID, err)
	} else {
		s.recordPromotionDone(replicaID, prepared.source.ProjectID)
	}
	if finished != nil {
		finished(err)
	}
}

// completeRecovering turns a panic in a run nobody waits on into the failure it is.
func (s *ProvisioningService) completeRecovering(ctx context.Context, prepared *preparedPromotion) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf(wrappedPair, ErrPromotionUnfinished, fmt.Errorf("panic: %v", recovered))
		}
	}()
	_, err = s.completePromotion(ctx, prepared)
	return err
}

// recordPromotionStart marks the replica's row as being promoted and clears an earlier failure, so a platform that
// dies from here on finds the run to resume.
func (s *ProvisioningService) recordPromotionStart(replica *domain.DatabaseInstance) error {
	marked := replica.Clone()
	marked.CurrentStage, marked.CurrentStep = domain.StagePromoting, ""
	marked.FailureStage, marked.FailureStep, marked.FailureReason = "", "", ""
	if err := s.store.Update(marked); err != nil {
		return fmt.Errorf("record the start of the promotion: %w", err)
	}
	return nil
}

// recordPromotionFailure leaves the replica a replica, with a safe sentence a status can show.
func (s *ProvisioningService) recordPromotionFailure(replicaID string, cause error) {
	row, err := s.store.FindByProjectID(replicaID)
	if err != nil || row == nil || !row.IsReadReplica() {
		return
	}
	failed := row.Clone()
	failed.CurrentStage, failed.CurrentStep = domain.StageCompleted, ""
	failed.FailureStage, failed.FailureReason = domain.StagePromoting, promotionFailureMessage(cause)
	if err := s.store.Update(failed); err != nil {
		log.Printf("ERROR: record the failed promotion of %s: %v", replicaID, err)
	}
}

// promotionFailureMessage is what a customer is told: the project limit, which is theirs to fix, or that the
// promotion did not finish and can be asked for again.
func promotionFailureMessage(cause error) string {
	var limit *OrgProjectLimitError
	if errors.As(cause, &limit) {
		return limit.Error()
	}
	return ErrPromotionUnfinished.Error()
}

// recordPromotionDone clears the mark from the promoted row and notes where it came from.
func (s *ProvisioningService) recordPromotionDone(replicaID, sourceID string) {
	row, err := s.store.FindByProjectID(replicaID)
	if err != nil || row == nil {
		return
	}
	done := row.Clone()
	done.CurrentStage, done.CurrentStep = domain.StageCompleted, promotedStep(sourceID)
	done.FailureStage, done.FailureStep, done.FailureReason = "", "", ""
	if err := s.store.Update(done); err != nil {
		log.Printf("ERROR: record the end of the promotion of %s: %v", replicaID, err)
	}
}

// ReadReplicaPromotion is the status of a replica's promotion, for a caller who may see the source.
func (s *ProvisioningService) ReadReplicaPromotion(ctx context.Context, sourceID, replicaID string) (*ReplicaPromotion, error) {
	source, err := s.promotionSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	row, err := s.store.FindByProjectID(replicaID)
	if err != nil || row == nil || row.OrgID != source.OrgID || replicaID == source.ProjectID {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, replicaID)
	}
	status := &ReplicaPromotion{ReplicaID: replicaID}
	switch {
	case !row.IsReadReplica() && row.CurrentStep == promotedStep(sourceID):
		status.State = PromotionDone
	case !row.IsReadReplica(), row.SourceProjectID != sourceID:
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, replicaID)
	case row.CurrentStage == domain.StagePromoting:
		status.State = s.runnerState(ctx, replicaID)
	case row.FailureStage == domain.StagePromoting && row.FailureReason != "":
		status.State, status.Message = PromotionFailed, row.FailureReason
	default:
		return nil, fmt.Errorf(namedFormat, ErrNoPromotion, replicaID)
	}
	return status, nil
}

// runnerState is running while some process holds the replica's lease, pending while none does. The probe takes
// the lease and gives it straight back.
func (s *ProvisioningService) runnerState(ctx context.Context, replicaID string) PromotionState {
	release, claimed, err := s.claimer().Claim(ctx, replicaID, OperationPromote)
	if err == nil && claimed {
		release()
		return PromotionPending
	}
	return PromotionRunning
}

// ResumeReadReplicaPromotions starts again every promotion a process that died left marked, one whose lease no
// one holds. Every step of a promotion can be repeated, so it picks up where the dead run stopped. Run at start.
func (s *ProvisioningService) ResumeReadReplicaPromotions(ctx context.Context) []string {
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list replicas to resume promotions: %v", err)
		return nil
	}
	var resumed []string
	for _, row := range all {
		if !row.IsReadReplica() || row.CurrentStage != domain.StagePromoting {
			continue
		}
		prepared, err := s.preparePromotion(ctx, row.SourceProjectID, row.ProjectID)
		if err != nil {
			log.Printf("resume the promotion of %s: %v", row.ProjectID, err)
			continue
		}
		go s.runPromotion(context.WithoutCancel(ctx), prepared, nil)
		resumed = append(resumed, row.ProjectID)
	}
	if len(resumed) > 0 {
		log.Printf("resumed replica promotions: %v", resumed)
	}
	return resumed
}
