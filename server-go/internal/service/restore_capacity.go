package service

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// ErrNoRoomToRestore marks a restore refused for want of the platform's room, whatever ran short.
var ErrNoRoomToRestore = errors.New(domain.MsgNoRoomToRestore)

// restoreRefusal reads as the restore's sentence and is still the refusal that caused it, so a
// caller answers it with the same status.
type restoreRefusal struct{ cause error }

func (e *restoreRefusal) Error() string        { return ErrNoRoomToRestore.Error() }
func (e *restoreRefusal) Unwrap() error        { return e.cause }
func (e *restoreRefusal) Is(target error) bool { return target == ErrNoRoomToRestore }

// AsRestoreRefusal gives a refusal for lack of room the restore's words; any other error is left alone.
func AsRestoreRefusal(err error) error {
	var nodes *NotEnoughNodesError
	if errors.Is(err, ErrNotEnoughCapacity) || errors.Is(err, ErrNoPodSlots) ||
		errors.Is(err, storagebudget.ErrExceeded) || errors.As(err, &nodes) {
		return &restoreRefusal{cause: err}
	}
	return err
}

// requireRestoreRoom refuses a restore the cluster cannot place, by the same
// rules as a new project: without them it creates a cluster whose pods are
// never scheduled and waits for it. Its volumes are held to the platform's
// storage budget too, in the order a new project is admitted (spread, storage,
// then CPU and memory).
func (s *ProvisioningService) requireRestoreRoom(ctx context.Context, source *domain.DatabaseInstance,
	tierType domain.TierType, tier config.TierConfig) error {
	return AsRestoreRefusal(s.askRestoreRoom(ctx, source, tierType, tier))
}

func (s *ProvisioningService) askRestoreRoom(ctx context.Context, source *domain.DatabaseInstance,
	tierType domain.TierType, tier config.TierConfig) error {
	if err := s.RequireNodeSpread(ctx, tierType, tier); err != nil {
		return err
	}
	if err := s.requireStorageRoom(ctx, s.databaseClass(source, nil), source.DBType, tier); err != nil {
		return err
	}
	if s.k8sClient == nil {
		return nil
	}
	return s.checkClusterCapacity(tier, source.DocumentDB && s.documentDBRealtimeOn(ctx))
}
