package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A project without a database has nothing to pause: its deletion stops the apps and the sites and begins the grace
// period at once, which keeps its files, stopped apps and settings.

// shortWorkWait is how long a deletion waits for other work on the project to end, asked every shortWorkAsk. It used
// to stop the apps first, and short work was over by then. Variables so that tests need not wait it out.
var (
	shortWorkWait = 20 * time.Second
	shortWorkAsk  = 500 * time.Millisecond
)

// scheduleWithoutDatabase takes the project's lease before anything stops: a deletion refused because the project is
// in use, or whose caller is gone by then, has stopped nothing. Once it holds the lease, its caller may leave.
func (s *ProvisioningService) scheduleWithoutDatabase(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	ctx = watchLease(ctx)
	release, err := s.holdAfterShortWork(ctx, projectID)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx = context.WithoutCancel(ctx)
	inst, err := foundProject(s.store, projectID)
	if err != nil {
		return nil, err
	}
	// Another click may have scheduled it while this one waited.
	if inst.Status == string(domain.StatusPendingDeletion) {
		return inst, nil
	}
	if err := s.refuseBeforeTheStop(ctx, inst); err != nil {
		return nil, err
	}
	var scheduled *domain.DatabaseInstance
	if inst, err = s.stopAndRead(ctx, projectID); err == nil {
		scheduled, err = s.scheduleHeld(ctx, inst, opts)
	}
	if err != nil && leaseLost(ctx) == nil {
		s.restoreServing(ctx, projectID)
	}
	return scheduled, err
}

// stopAndRead stops the project for its deletion and reads it again: its owner may have protected it meanwhile, and
// the schedule writes the whole row.
func (s *ProvisioningService) stopAndRead(ctx context.Context, projectID string) (*domain.DatabaseInstance, error) {
	if err := s.stopForDeletion(ctx, projectID); err != nil {
		return nil, err
	}
	return foundProject(s.store, projectID)
}

// refuseBeforeTheStop says under the lease what scheduling would refuse after the apps are down.
func (s *ProvisioningService) refuseBeforeTheStop(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !awaitsNoWork(inst) {
		return fmt.Errorf("%w: %s is now %s", storage.ErrProjectStatusChanged, inst.ProjectID, inst.Status)
	}
	if isProtected(inst) {
		return fmt.Errorf(errForProjectFmt, ErrDeletionProtected, inst.ProjectID)
	}
	return s.refuseWhileOthersDependOn(ctx, inst)
}

// awaitsNoWork reports a project that still has no database and builds none.
func awaitsNoWork(inst *domain.DatabaseInstance) bool {
	return inst.NoDatabase && inst.Status == string(domain.StatusActive)
}

// holdAfterShortWork is holdLifecycle asked again while short work has the project. A project that builds its
// database is busy for long, and its caller is told at once.
func (s *ProvisioningService) holdAfterShortWork(ctx context.Context, projectID string) (func(), error) {
	waitCtx, stop := context.WithTimeout(ctx, shortWorkWait)
	defer stop()
	for {
		release, err := s.holdLifecycle(ctx, projectID)
		if !errors.Is(err, ErrProjectOperationRunning) {
			return release, err
		}
		if inst, readErr := s.store.FindByProjectID(projectID); readErr != nil || inst == nil || !awaitsNoWork(inst) {
			return nil, err
		}
		select {
		case <-waitCtx.Done():
			log.Printf("action=schedule_deletion project=%s status=busy", projectID)
			return nil, err
		case <-time.After(shortWorkAsk):
		}
	}
}
