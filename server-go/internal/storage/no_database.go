package storage

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// statusMovedFormat refuses a write whose row no longer holds the status it was read at.
const statusMovedFormat = "%w: %s is %s, expected %s"

// ApplyStartDatabaseAdd is the in-memory stores' StartDatabaseAdd: the row to
// keep, or why the stored one no longer takes the add. Callers hold their lock.
func ApplyStartDatabaseAdd(rows map[string]*domain.DatabaseInstance, inst *domain.DatabaseInstance,
	from string, maxProjects int) (*domain.DatabaseInstance, error) {
	stored, ok := rows[inst.ProjectID]
	if !ok {
		return nil, ErrProjectNotFound
	}
	if err := CheckUpdatable(stored); err != nil {
		return nil, err
	}
	reopening := from == string(domain.StageFailed)
	if !reopening && !stored.NoDatabase {
		return nil, fmt.Errorf("%w: %s", ErrProjectHasDatabase, stored.ProjectID)
	}
	if stored.Status != from || (reopening && stored.NoDatabase) {
		return nil, fmt.Errorf(statusMovedFormat, ErrProjectStatusChanged, stored.ProjectID, stored.Status, from)
	}
	if reopening && maxProjects > 0 {
		if err := AdmitReopenedFailed(rows, stored, maxProjects); err != nil {
			return nil, err
		}
	}
	updated := inst.Clone()
	updated.OrgID, updated.NoDatabase = stored.OrgID, true
	if updated.Copies == nil {
		updated.Copies = stored.Copies
	}
	return updated, nil
}

// ApplyDatabaseActivated is the in-memory stores' ActivateAddedDatabase.
func ApplyDatabaseActivated(stored, inst *domain.DatabaseInstance, expected string) (*domain.DatabaseInstance, error) {
	if err := CheckUpdatable(stored); err != nil {
		return nil, err
	}
	if !stored.NoDatabase {
		return nil, fmt.Errorf("%w: %s", ErrProjectHasDatabase, stored.ProjectID)
	}
	if stored.Status != expected {
		return nil, fmt.Errorf("%w: %s is %s, expected %s", ErrProjectStatusChanged, stored.ProjectID, stored.Status, expected)
	}
	updated := inst.Clone()
	updated.OrgID, updated.StorageSize = stored.OrgID, stored.StorageSize
	updated.NoDatabase = false
	return updated, nil
}

// ApplyRollbackRetry is the in-memory stores' RecordRollbackRetry.
func ApplyRollbackRetry(stored *domain.DatabaseInstance, rollbackLog, failureReason, expected string) (*domain.DatabaseInstance, error) {
	if err := CheckUpdatable(stored); err != nil {
		return nil, err
	}
	if stored.Status != expected {
		return nil, fmt.Errorf("%w: %s is %s, expected %s", ErrProjectStatusChanged, stored.ProjectID, stored.Status, expected)
	}
	updated := stored.Clone()
	updated.RollbackLog, updated.FailureReason = rollbackLog, failureReason
	return updated, nil
}

// ApplyReopenFailed is a failed project as its retry builds from it: without a
// database, on the given plan, the failure and the settings kept.
func ApplyReopenFailed(stored *domain.DatabaseInstance, tier domain.TierType) (*domain.DatabaseInstance, error) {
	if err := CheckUpdatable(stored); err != nil {
		return nil, err
	}
	if stored.Status != string(domain.StageFailed) || stored.NoDatabase {
		return nil, fmt.Errorf("%w: %s is not a failed project with a database", ErrProjectStatusChanged, stored.ProjectID)
	}
	updated := stored.Clone()
	updated.Status = string(domain.StatusActive)
	updated.CurrentStage = domain.StageCompleted
	updated.CurrentStep = ""
	updated.NoDatabase = true
	updated.Tier = tier
	updated.Host, updated.ReadOnlyHost, updated.DatabaseName, updated.Username = "", "", "", ""
	updated.SSLMode, updated.PoolerHost, updated.MetricsEndpoint = "", "", ""
	updated.Port = nil
	return updated, nil
}
