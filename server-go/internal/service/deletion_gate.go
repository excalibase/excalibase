package service

import "errors"

// ErrStoreCannotGateDeletion is a project store that cannot claim a row on a condition of its status.
var ErrStoreCannotGateDeletion = errors.New("this project store cannot claim a project for deletion on a condition")

// statusGatedDeletion is a store that claims a row for deletion only while its status is one of those named.
type statusGatedDeletion interface {
	BeginDeletionIfStatus(projectID string, deleteBackups *bool, allowed ...string) (bool, error)
}

// beginDeletionOf claims the row, on its status when the caller asked for that.
func (s *ProvisioningService) beginDeletionOf(projectID string, opts DeprovisionOptions) (bool, error) {
	if len(opts.onlyStatuses) == 0 {
		return s.store.BeginDeletion(projectID, opts.DeleteBackups)
	}
	gated, ok := s.store.(statusGatedDeletion)
	if !ok {
		return false, ErrStoreCannotGateDeletion
	}
	return gated.BeginDeletionIfStatus(projectID, opts.DeleteBackups, opts.onlyStatuses...)
}
