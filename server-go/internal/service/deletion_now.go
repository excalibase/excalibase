package service

import (
	"context"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// DeleteNow deletes a project without its grace period (EXC-1111b): the owner typed the project's id to say so.
// It works for a running or paused project and for one whose 7 days are already running. The backups go with
// it, always: that is what the confirmation promised. Protection, replicas and apps that depend on the project
// refuse it as they refuse any delete. The teardown runs in the answer.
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

// admitDeleteNow refuses what no delete may do, before anything is stopped, then stops what a running project
// serves, so nothing writes while its data is read and removed. It returns the options the teardown runs with.
func (s *ProvisioningService) admitDeleteNow(ctx context.Context, projectID string, opts DeprovisionOptions) (DeprovisionOptions, error) {
	yes := true
	opts.DeleteBackups = &yes
	if err := s.checkDeletable(ctx, projectID, opts); err != nil {
		return opts, err
	}
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return opts, fmt.Errorf(namedFormat, ErrProjectNotFound, projectID)
	}
	if err := s.checkExpectedLast(ctx, inst, opts); err != nil {
		return opts, err
	}
	if domain.IsDeletionStatus(inst.Status) || inst.Status == string(domain.StatusPendingDeletion) {
		// Stopped already by its grace period or by a teardown under way.
		return opts, nil
	}
	if err := s.stopWorkloads(context.WithoutCancel(ctx), projectID); err != nil {
		log.Printf("action=delete_now project=%s status=not_stopped err=%v", projectID, err)
		return opts, err
	}
	return opts, nil
}
