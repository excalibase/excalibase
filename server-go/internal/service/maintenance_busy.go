package service

import (
	"context"
	"fmt"
	"time"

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

// MaintenanceChoiceRecorder keeps that an owner named their own choice of
// taking part in the weekly updates, so a backfill never overrides it.
type MaintenanceChoiceRecorder interface {
	RecordMaintenanceChoice(ctx context.Context, projectID string, at time.Time) error
}

// SetMaintenanceChoices wires where SetMaintenanceWindow records an owner's choice.
func (s *ProvisioningService) SetMaintenanceChoices(recorder MaintenanceChoiceRecorder) {
	s.maintenanceChoices = recorder
}

// MaintenanceHistoryReader lists a database's past weekly updates, newest first.
type MaintenanceHistoryReader interface {
	MaintenanceUpdates(ctx context.Context, projectID string, limit int) ([]domain.MaintenanceUpdate, error)
}

// SetMaintenanceHistory wires what GetMaintenanceWindow reads to skip a window already served.
func (s *ProvisioningService) SetMaintenanceHistory(reader MaintenanceHistoryReader) {
	s.maintenanceHistory = reader
}
