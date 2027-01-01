package service

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// DeleteNow deletes a project without its grace period (EXC-1111b): the owner typed the project's id to say so.
// It works for a running or paused project and for one whose 7 days are already running. The backups go with
// it, always: that is what the confirmation promised. Protection, replicas and apps that depend on the project
// refuse it as they refuse any delete, and then nothing was stopped. Once DELETING is recorded the project goes, also
// when its apps do not stop. The teardown runs in the answer.
func (s *ProvisioningService) DeleteNow(ctx context.Context, projectID string, opts DeprovisionOptions) error {
	opts, err := s.admitDeleteNow(ctx, projectID, opts)
	if err != nil {
		return err
	}
	return s.DeprovisionWithOptions(ctx, projectID, opts)
}

// DeleteNowInBackground is DeleteNow answered once the project is recorded as DELETING: the teardown goes on
// after the answer, and its outcome is on the project (the row gone, or DELETING with the failing step).
func (s *ProvisioningService) DeleteNowInBackground(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	opts, err := s.admitDeleteNow(ctx, projectID, opts)
	if err != nil {
		return nil, err
	}
	return s.deprovisionDetached(ctx, projectID, opts)
}

// admitDeleteNow refuses what no delete may do. It stops nothing: that is the teardown's first step, once the project
// is recorded as DELETING. It returns the options the teardown runs with.
func (s *ProvisioningService) admitDeleteNow(ctx context.Context, projectID string, opts DeprovisionOptions) (DeprovisionOptions, error) {
	yes := true
	opts.DeleteBackups = &yes
	if err := s.checkDeletable(ctx, projectID, opts); err != nil {
		return opts, err
	}
	inst, err := foundProject(s.store, projectID)
	if err != nil {
		return opts, err
	}
	if err := s.checkExpectedLast(ctx, inst, opts); err != nil {
		return opts, err
	}
	return opts, nil
}

// stopFirstSteps stops what the project serves before its parts are removed, when its backups go too: nothing may
// write while its data is removed. It comes after the record, so a deletion cut off here is finished by another server.
func (s *ProvisioningService) stopFirstSteps(deleteBackups bool) []deletionStep {
	if !deleteBackups || s.workloads == nil && s.siteRouter == nil {
		return nil
	}
	return []deletionStep{{domain.DeletionStepStopWorkloads, s.stopBeforeTeardown}}
}

// stopBeforeTeardown never fails the deletion: the steps after it remove the apps in any case, and a deletion that
// goes on after a cut may find them half removed.
func (s *ProvisioningService) stopBeforeTeardown(ctx context.Context, inst *domain.DatabaseInstance) error {
	if err := s.stopWorkloads(ctx, inst.ProjectID); err != nil {
		log.Printf("action=delete project=%s status=not_stopped err=%v", inst.ProjectID, err)
	}
	return nil
}
