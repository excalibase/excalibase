package storage

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var (
	// ErrMaintenanceUpdateRunning refuses a second update while the project's
	// last one is unfinished.
	ErrMaintenanceUpdateRunning = errors.New("a maintenance update of this project is already running")
	// ErrMaintenanceWindowServed refuses a second run of one project in the
	// same window occurrence, whatever the first one's outcome.
	ErrMaintenanceWindowServed = errors.New("this project was already served in this maintenance window")
)

// MaintenanceUpdateStore keeps each automatic maintenance update (EXC-751).
type MaintenanceUpdateStore interface {
	// StartMaintenanceUpdate records a RUNNING update; ErrMaintenanceUpdateRunning
	// or ErrMaintenanceWindowServed when the project has one or was served.
	StartMaintenanceUpdate(ctx context.Context, run *domain.MaintenanceUpdate) error
	// FinishMaintenanceUpdate ends a RUNNING update with status and error; an
	// update that is not running is left as it is and reports false.
	FinishMaintenanceUpdate(ctx context.Context, id, status, errText string, at time.Time) (bool, error)
	// RunningMaintenanceUpdates are every project's unfinished updates.
	RunningMaintenanceUpdates(ctx context.Context) ([]domain.MaintenanceUpdate, error)
	// MaintenanceUpdates are the project's runs, newest first.
	MaintenanceUpdates(ctx context.Context, projectID string, limit int) ([]domain.MaintenanceUpdate, error)
	// RecordMaintenanceSkip keeps why the project was left alone, replacing the last reason.
	RecordMaintenanceSkip(ctx context.Context, projectID, reason string, at time.Time) error
	// ClearMaintenanceSkip forgets the reason once the project is no longer skipped.
	ClearMaintenanceSkip(ctx context.Context, projectID string) error
	// MaintenanceSkip is the project's last skip reason, or nil.
	MaintenanceSkip(ctx context.Context, projectID string) (*domain.MaintenanceSkip, error)
	// RecordMaintenanceChoice keeps that the project's owner named their own choice
	// of taking part, which BackfillMaintenanceDefault never overrides.
	RecordMaintenanceChoice(ctx context.Context, projectID string, at time.Time) error
	// BackfillMaintenanceDefault runs once per install: it moves the databases that
	// read as opted out and whose owner never recorded a choice (an older release
	// wrote FALSE for them) to taking part, and reports how many. Later calls change nothing.
	BackfillMaintenanceDefault(ctx context.Context) (int64, error)
}
