package storage

import (
	"fmt"
	"maps"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ApplyDatabaseChoices is the in-memory stores' RecordDatabaseChoices: the
// stored row with the new database's create-time choices written onto it.
func ApplyDatabaseChoices(stored, choices *domain.DatabaseInstance, expected string) (*domain.DatabaseInstance, error) {
	if err := CheckUpdatable(stored); err != nil {
		return nil, err
	}
	if !stored.NoDatabase {
		return nil, fmt.Errorf("%w: %s", ErrProjectHasDatabase, stored.ProjectID)
	}
	if stored.Status != expected {
		return nil, fmt.Errorf("%w: %s is %s, expected %s", ErrProjectStatusChanged, stored.ProjectID, stored.Status, expected)
	}
	updated := stored.Clone()
	updated.DocumentDB = choices.DocumentDB
	updated.StorageClass = choices.StorageClass
	updated.Parameters = maps.Clone(choices.Parameters)
	updated.StorageSize = choices.StorageSize
	if choices.Copies != nil {
		recorded := *choices.Copies
		updated.Copies = &recorded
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

// ApplyReopenFailed is the in-memory stores' ReopenFailedForDatabase.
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

// ApplyReturnReopened is the in-memory stores' ReturnReopenedToFailed.
func ApplyReturnReopened(stored *domain.DatabaseInstance) (*domain.DatabaseInstance, error) {
	if err := CheckUpdatable(stored); err != nil {
		return nil, err
	}
	if stored.Status != string(domain.StatusActive) || !stored.NoDatabase || stored.FailureReason == "" {
		return nil, fmt.Errorf("%w: %s is not a reopened failed project", ErrProjectStatusChanged, stored.ProjectID)
	}
	updated := stored.Clone()
	updated.Status = string(domain.StageFailed)
	updated.CurrentStage = domain.StageFailed
	updated.CurrentStep = ""
	updated.NoDatabase = false
	return updated, nil
}
