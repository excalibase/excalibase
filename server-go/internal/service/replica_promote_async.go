package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/storage"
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
	// Joined is set on the answer to a start that found the promotion already running and started nothing.
	Joined bool
}

// The step column of a replica's row names the source of its promotion from the start, so the status still reads
// "done" from that source after the row flips and names none, and a crash between the flip and the end record can
// be settled. promotingStep is kept while it runs, promotedStep once it ended.
const (
	promotingStepPrefix = "promoting from "
	promotedStepPrefix  = "promoted from "
)

func promotingStep(sourceID string) string { return promotingStepPrefix + sourceID }
func promotedStep(sourceID string) string  { return promotedStepPrefix + sourceID }

// isPromotedFrom is a row that was promoted from the source, finished or not yet recorded as finished.
func isPromotedFrom(row *domain.DatabaseInstance, sourceID string) bool {
	return !row.IsReadReplica() && (row.CurrentStep == promotedStep(sourceID) || row.CurrentStep == promotingStep(sourceID))
}

// StartReadReplicaPromotion claims a replica's promotion and runs it in the background (EXC-956). Every refusal
// that PromoteReadReplica makes comes back here, before anything is changed. The run holds the replica's lease to
// its end, on a context the caller cannot cancel; finished, when set, is told how it ended. Asking again while it
// runs answers the run that is going.
func (s *ProvisioningService) StartReadReplicaPromotion(ctx context.Context, sourceID, replicaID string, finished func(error)) (*ReplicaPromotion, error) {
	prepared, err := s.preparePromotion(ctx, sourceID, replicaID)
	if errors.Is(err, ErrProjectOperationRunning) {
		if status, found := s.runningPromotion(ctx, sourceID, replicaID); found {
			status.Joined = true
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
	s.startPromotionRun(ctx, prepared, finished)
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
	switch {
	case finished != nil:
		finished(err)
	default:
		s.reportResumed(ctx, prepared.source.ProjectID, replicaID, err)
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
	marked.CurrentStage, marked.CurrentStep = domain.StagePromoting, promotingStep(replica.SourceProjectID)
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
	if err != nil {
		return nil, storage.ReadFailed("project "+replicaID, err)
	}
	if row == nil || row.OrgID != source.OrgID || replicaID == source.ProjectID {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, replicaID)
	}
	status := &ReplicaPromotion{ReplicaID: replicaID}
	switch {
	case isPromotedFrom(row, sourceID):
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

// runnerState is running while some process holds the replica's promotion run, pending while none does. The probe
// takes the run's own key and gives it straight back; the lifecycle lease is never touched.
func (s *ProvisioningService) runnerState(ctx context.Context, replicaID string) PromotionState {
	if s.runnerAlive(ctx, replicaID) {
		return PromotionRunning
	}
	return PromotionPending
}

func (s *ProvisioningService) runnerAlive(ctx context.Context, replicaID string) bool {
	release, claimed, err := s.promotionRunners().ClaimPromotionRunner(ctx, replicaID)
	if err == nil && claimed {
		release()
		return false
	}
	return true
}
