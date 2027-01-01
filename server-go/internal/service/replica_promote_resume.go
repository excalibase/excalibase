package service

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// promotionHooks is what a platform wires into promotions that no request waits on. The observer may be set while
// a resumed run ends, so both go through the mutex, and an outcome that arrives before there is an observer waits
// for it: no audit is dropped.
type promotionHooks struct {
	mu       sync.Mutex
	observer func(ctx context.Context, sourceID, replicaID string, err error)
	waiting  []promotionOutcome
	// runs counts the background runs of this process, so whoever must outlive them can wait for their end.
	runs sync.WaitGroup
}

// startPromotionRun runs a prepared promotion on a context its caller cannot cancel, and counts it until it ended.
func (s *ProvisioningService) startPromotionRun(ctx context.Context, prepared *preparedPromotion, finished func(error)) {
	background := context.WithoutCancel(ctx)
	s.promotions.runs.Go(func() { s.runPromotion(background, prepared, finished) })
}

type promotionOutcome struct {
	sourceID, replicaID string
	err                 error
}

// SetPromotionObserver names who is told how a resumed promotion ended; a request's own run reports to its caller.
// Outcomes that came before it are delivered now.
func (s *ProvisioningService) SetPromotionObserver(observer func(ctx context.Context, sourceID, replicaID string, err error)) {
	s.promotions.mu.Lock()
	s.promotions.observer = observer
	var waiting []promotionOutcome
	if observer != nil {
		waiting, s.promotions.waiting = s.promotions.waiting, nil
	}
	s.promotions.mu.Unlock()
	for _, outcome := range waiting {
		observer(context.Background(), outcome.sourceID, outcome.replicaID, outcome.err)
	}
}

// reportResumed tells the observer how a run nobody waits on ended, or keeps the outcome until there is one.
func (s *ProvisioningService) reportResumed(ctx context.Context, sourceID, replicaID string, err error) {
	s.promotions.mu.Lock()
	observer := s.promotions.observer
	if observer == nil {
		s.promotions.waiting = append(s.promotions.waiting, promotionOutcome{sourceID, replicaID, err})
	}
	s.promotions.mu.Unlock()
	if observer != nil {
		observer(ctx, sourceID, replicaID, err)
	}
}

var errPromotionNotMarked = errors.New("the replica is no longer marked as being promoted")

// prepareMarkedPromotion prepares the promotion of a replica a resume found marked, and checks under the lease
// that it still is: a run that ended while the resume waited for the lease must not start again.
func (s *ProvisioningService) prepareMarkedPromotion(ctx context.Context, replicaID string) (*preparedPromotion, error) {
	row, err := foundProject(s.store, replicaID)
	if err != nil {
		return nil, err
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
	all, err := s.markedPromotions()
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
	s.startPromotionRun(ctx, prepared, nil)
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
	_, releaseLifecycle, err := s.holdProject(ctx, row.ProjectID, OperationPromote, anyStatus)
	if err != nil {
		return false // busy: the next look does it
	}
	defer releaseLifecycle()
	current, err := s.store.FindByProjectID(row.ProjectID)
	if err != nil || current == nil || current.IsReadReplica() || current.CurrentStage != domain.StagePromoting {
		return false
	}
	s.dropStreamingSecrets(ctx, current)
	s.recordPromotionDone(current.ProjectID, sourceID)
	s.reportResumed(ctx, sourceID, current.ProjectID, nil)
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

// markedPromotions reads the rows marked as being promoted; a store that cannot list them alone is read whole.
func (s *ProvisioningService) markedPromotions() ([]*domain.DatabaseInstance, error) {
	if lister, ok := s.store.(storage.PromotionMarkLister); ok {
		return lister.FindMarkedPromotions()
	}
	return s.store.FindAll()
}
