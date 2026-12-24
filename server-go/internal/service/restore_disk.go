package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"k8s.io/apimachinery/pkg/api/resource"
)

var (
	// ErrRestoreDiskAbovePlan refuses a restore whose source disk is larger
	// than the target plan allows: the data may not fit, and a disk cannot be
	// shrunk to make it.
	ErrRestoreDiskAbovePlan = errors.New("the source's disk is larger than the organization's plan allows")
	// ErrRestoreSourceDiskUnknown refuses a restore from a project with no
	// recorded disk: it may have grown, so the plan's start is not a size.
	ErrRestoreSourceDiskUnknown = errors.New("the source project records no disk size")
)

// RequireRestoreDiskFits refuses, before anything is created, a restore whose
// source disk the organisation's current plan cannot hold.
func (s *ProvisioningService) RequireRestoreDiskFits(ctx context.Context, source *domain.DatabaseInstance) error {
	tierType, err := s.orgTier(ctx, source.OrgID)
	if err != nil {
		return err
	}
	tier, err := s.tierConfig(ctx, tierType)
	if err != nil {
		return err
	}
	disk, err := restoreDisk(source, tier)
	if err != nil {
		return err
	}
	instances, err := s.restoreInstances(ctx, source, tier)
	if err != nil {
		return err
	}
	return s.RequireStorageForDatabase(ctx, instances, volumeSize(source.DBType, disk))
}

// restoreInstances is how many volumes a restore of source takes: the copies its source runs when copies
// are the database's own choice, otherwise the plan's count.
func (s *ProvisioningService) restoreInstances(ctx context.Context, source *domain.DatabaseInstance, tier config.TierConfig) (int, error) {
	sized, err := s.restoreCopies(ctx, source, tier)
	if err != nil {
		return 0, err
	}
	return sized.Instances, nil
}

// restoreDisk is the disk a project restored from source gets on tier: the
// source's recorded disk, never below the plan's start.
func restoreDisk(source *domain.DatabaseInstance, tier config.TierConfig) (string, error) {
	recorded, err := resource.ParseQuantity(source.StorageSize)
	if source.StorageSize == "" || err != nil {
		return "", fmt.Errorf("%w: %s", ErrRestoreSourceDiskUnknown, source.ProjectID)
	}
	start, err := resource.ParseQuantity(tier.StorageSize)
	if err != nil {
		return "", fmt.Errorf(planDiskFormat, tier.StorageSize, err)
	}
	within, err := diskWithinPlan(recorded, tier)
	if err != nil {
		return "", err
	}
	if !within && source.DBType == domain.MySQL {
		// A logical dump needs room for the data, not the source's disk;
		// the restore proves the data fits or is rolled back.
		return tier.MaxStorageSize, nil
	}
	if !within {
		return "", fmt.Errorf("%w: the plan allows up to %s and the source's disk is %s", ErrRestoreDiskAbovePlan, tier.MaxStorageSize, source.StorageSize)
	}
	// Above the plan's largest and still within it: the extra gigabyte of a full disk, which is not part
	// of the plan. The new volume has room for that data anyway (EXC-1260).
	if most, err := resource.ParseQuantity(tier.MaxStorageSize); err == nil && recorded.Cmp(most) > 0 {
		return tier.MaxStorageSize, nil
	}
	if recorded.Cmp(start) < 0 {
		return tier.StorageSize, nil
	}
	return source.StorageSize, nil
}
