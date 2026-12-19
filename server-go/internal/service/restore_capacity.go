package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// requireRestoreRoom refuses a restore the cluster cannot place, by the same
// rules as a new project: without them it creates a cluster whose pods are
// never scheduled and waits for it. Its volumes are held to the platform's
// storage budget too, in the order a new project is admitted (spread, storage,
// then CPU and memory).
func (s *ProvisioningService) requireRestoreRoom(ctx context.Context, source *domain.DatabaseInstance,
	tierType domain.TierType, tier config.TierConfig) error {
	if err := s.RequireNodeSpread(ctx, tierType, tier); err != nil {
		return err
	}
	if err := s.RequireStorageForDatabase(ctx, tier.Instances, tier.StorageSize); err != nil {
		return err
	}
	if s.k8sClient == nil {
		return nil
	}
	return s.checkClusterCapacity(tier, source.DocumentDB && s.documentDBRealtimeOn(ctx))
}
