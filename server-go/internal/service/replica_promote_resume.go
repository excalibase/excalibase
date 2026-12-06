package service

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// promotionHooks is what a platform wires into promotions that no request waits on.
type promotionHooks struct {
	// observer is told how a resumed run ended, to write the audit the request would have.
	observer func(ctx context.Context, sourceID, replicaID string, err error)
}

// SetPromotionObserver names who is told how a resumed promotion ended; a request's own run reports to its caller.
func (s *ProvisioningService) SetPromotionObserver(observer func(ctx context.Context, sourceID, replicaID string, err error)) {
	s.promotions.observer = observer
}

var errPromotionNotMarked = errors.New("the replica is no longer marked as being promoted")

// prepareMarkedPromotion prepares the promotion of a replica a resume found marked, and checks under the lease
// that it still is: a run that ended while the resume waited for the lease must not start again.
func (s *ProvisioningService) prepareMarkedPromotion(ctx context.Context, replicaID string) (*preparedPromotion, error) {
	row, err := s.store.FindByProjectID(replicaID)
	if err != nil || row == nil {
		return nil, ErrProjectNotFound
	}
	prepared, err := s.preparePromotion(ctx, row.SourceProjectID, replicaID)
	if err != nil {
		return nil, err
	}
	if prepared.replica.CurrentStage != domain.StagePromoting {
		prepared.release()
		return nil, errPromotionNotMarked
	}
	return prepared, nil
}

// ResumeReadReplicaPromotions starts again every promotion that is marked and that no process runs: a process that
// died left it. Every step of a promotion can be repeated, so it picks up where the dead run stopped. A replica
// the resume refuses (not ready, its project busy) keeps its mark and is tried again by the next call. A primary
// that a crash left marked, after the row flipped and before the end was recorded, is settled.
func (s *ProvisioningService) ResumeReadReplicaPromotions(ctx context.Context) []string {
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list replicas to resume promotions: %v", err)
		return nil
	}
	var resumed []string
	for _, row := range all {
		if row.CurrentStage == domain.StagePromoting && s.resumeOne(ctx, row) {
			resumed = append(resumed, row.ProjectID)
		}
	}
	if len(resumed) > 0 {
		log.Printf("resumed replica promotions: %v", resumed)
	}
	return resumed
}

// resumeOne resumes one marked row and says whether it did. A refusal other than "someone runs it" is logged: the
// next call tries again.
func (s *ProvisioningService) resumeOne(ctx context.Context, row *domain.DatabaseInstance) bool {
	if !row.IsReadReplica() {
		return s.settleMarkedPrimary(ctx, row)
	}
	prepared, err := s.prepareMarkedPromotion(ctx, row.ProjectID)
	if err != nil {
		if !errors.Is(err, ErrProjectOperationRunning) && !errors.Is(err, errPromotionNotMarked) {
			log.Printf("resume the promotion of %s, to try again: %v", row.ProjectID, err)
		}
		return false
	}
	go s.runPromotion(context.WithoutCancel(ctx), prepared, nil)
	return true
}

// settleMarkedPrimary ends the record of a promotion whose row flipped and whose end was never written.
func (s *ProvisioningService) settleMarkedPrimary(ctx context.Context, row *domain.DatabaseInstance) bool {
	sourceID, ok := strings.CutPrefix(row.CurrentStep, promotingStepPrefix)
	if !ok {
		return false
	}
	release, claimed, err := s.promotionRunners().ClaimPromotionRunner(ctx, row.ProjectID)
	if err != nil || !claimed {
		return false
	}
	defer release()
	current, err := s.store.FindByProjectID(row.ProjectID)
	if err != nil || current == nil || current.IsReadReplica() || current.CurrentStage != domain.StagePromoting {
		return false
	}
	s.dropStreamingSecrets(ctx, current)
	s.recordPromotionDone(current.ProjectID, sourceID)
	return true
}

// RunPromotionResumes resumes promotions now and then every interval until ctx ends. A replica deploy stops the
// pod that held a run, and the pod that replaced it started before that: only a later look finds the run.
func (s *ProvisioningService) RunPromotionResumes(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		s.ResumeReadReplicaPromotions(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *ProvisioningService) promotionRunners() promotionRunnerClaimer {
	if runners, ok := s.claimer().(promotionRunnerClaimer); ok {
		return runners
	}
	return unavailableRunners{}
}

type unavailableRunners struct{}

func (unavailableRunners) ClaimPromotionRunner(context.Context, string) (func(), bool, error) {
	return nil, false, nil
}
