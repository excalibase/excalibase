package service

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// latestMajorUpgrade is the slice of MajorUpgradeStore the busy check reads.
type latestMajorUpgrade interface {
	LatestMajorUpgrade(ctx context.Context, projectID string) (*domain.MajorUpgrade, error)
}

// MaintenanceBusyOnMajorUpgrade is the updater's Busy check: a major upgrade
// that has not ended owns the database, and an error reading it counts as busy.
func MaintenanceBusyOnMajorUpgrade(runs latestMajorUpgrade) func(ctx context.Context, projectID string) (string, error) {
	return func(ctx context.Context, projectID string) (string, error) {
		latest, err := runs.LatestMajorUpgrade(ctx, projectID)
		if err != nil {
			return "", fmt.Errorf("read major upgrade: %w", err)
		}
		if latest != nil && !latest.Finished() {
			return "a major upgrade is running", nil
		}
		return "", nil
	}
}

// MaintenanceSkipReader says why the weekly updates last left a database alone.
type MaintenanceSkipReader interface {
	MaintenanceSkip(ctx context.Context, projectID string) (*domain.MaintenanceSkip, error)
}

// SetMaintenanceSkips wires what GetMaintenanceWindow shows of a skipped database.
func (s *ProvisioningService) SetMaintenanceSkips(reader MaintenanceSkipReader) {
	s.maintenanceSkips = reader
}
