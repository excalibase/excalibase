package service

import (
	"context"
	"errors"
)

// ErrStoreCannotGateDeletion is a project store that cannot claim a row on a condition of its status.
var ErrStoreCannotGateDeletion = errors.New("this project store cannot claim a project for deletion on a condition")

// statusGatedDeletion is a store that claims a row for deletion only while its status is one of those named.
type statusGatedDeletion interface {
	BeginDeletionIfStatus(projectID string, deleteBackups *bool, allowed ...string) (bool, error)
}

// beginDeletionOf claims the row, on its status when the caller asked for that.
func (s *ProvisioningService) beginDeletionOf(ctx context.Context, projectID string, opts DeprovisionOptions) (deleteBackups bool, err error) {
	if len(opts.onlyStatuses) == 0 {
		err = whileHeld(ctx, func() (err error) {
			deleteBackups, err = s.store.BeginDeletion(projectID, opts.DeleteBackups)
			return err
		})
		return deleteBackups, err
	}
	gated, ok := s.store.(statusGatedDeletion)
	if !ok {
		return false, ErrStoreCannotGateDeletion
	}
	err = whileHeld(ctx, func() (err error) {
		deleteBackups, err = gated.BeginDeletionIfStatus(projectID, opts.DeleteBackups, opts.onlyStatuses...)
		return err
	})
	return deleteBackups, err
}
