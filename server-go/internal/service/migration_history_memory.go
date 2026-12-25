package service

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// MemoryMigrationHistoryStore keeps records in memory: for tests and for a
// platform that has no Postgres store to give.
type MemoryMigrationHistoryStore struct {
	mu   sync.Mutex
	rows map[string]map[string]domain.MigrationRecord
}

func NewMemoryMigrationHistoryStore() *MemoryMigrationHistoryStore {
	return &MemoryMigrationHistoryStore{rows: map[string]map[string]domain.MigrationRecord{}}
}

func (m *MemoryMigrationHistoryStore) insertLocked(record domain.MigrationRecord) bool {
	project := m.rows[record.ProjectID]
	if project == nil {
		project = map[string]domain.MigrationRecord{}
		m.rows[record.ProjectID] = project
	}
	if _, taken := project[record.ID]; taken {
		return false
	}
	project[record.ID] = record
	return true
}

func (m *MemoryMigrationHistoryStore) Insert(_ context.Context, record domain.MigrationRecord) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.insertLocked(record), nil
}

func (m *MemoryMigrationHistoryStore) List(_ context.Context, projectID string) ([]domain.MigrationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	records := make([]domain.MigrationRecord, 0, len(m.rows[projectID]))
	for _, record := range m.rows[projectID] {
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ID < records[j].ID })
	return records, nil
}

func (m *MemoryMigrationHistoryStore) ImportAll(_ context.Context, records []domain.MigrationRecord) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	added := 0
	for _, record := range records {
		if m.insertLocked(record) {
			added++
		}
	}
	return added, nil
}

func (m *MemoryMigrationHistoryStore) ReplaceAll(_ context.Context, projectID string, records []domain.MigrationRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, projectID)
	for _, record := range records {
		record.ProjectID = projectID
		m.insertLocked(record)
	}
	return nil
}

func (m *MemoryMigrationHistoryStore) Get(_ context.Context, projectID, id string) (*domain.MigrationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	record, held := m.rows[projectID][id]
	if !held {
		return nil, nil
	}
	return &record, nil
}

func (m *MemoryMigrationHistoryStore) Settle(_ context.Context, record domain.MigrationRecord) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, ok := m.rows[record.ProjectID][record.ID]
	if !ok || held.Status != migrationStatusRunning {
		return false, nil
	}
	m.rows[record.ProjectID][record.ID] = record
	return true, nil
}

// Resolve replaces a record whose outcome is unknown; false means it no longer is.
func (m *MemoryMigrationHistoryStore) Resolve(_ context.Context, record domain.MigrationRecord) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, ok := m.rows[record.ProjectID][record.ID]
	if !ok || !held.OutcomeUnknown {
		return false, nil
	}
	m.rows[record.ProjectID][record.ID] = record
	return true, nil
}

func (m *MemoryMigrationHistoryStore) SettleRead(_ context.Context, record domain.MigrationRecord, readTransactionID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, ok := m.rows[record.ProjectID][record.ID]
	if !ok || held.Status != migrationStatusRunning || held.TransactionID != readTransactionID {
		return false, nil
	}
	m.rows[record.ProjectID][record.ID] = record
	return true, nil
}

func (m *MemoryMigrationHistoryStore) SaveTransaction(_ context.Context, projectID, id, transactionID, database string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, ok := m.rows[projectID][id]
	if !ok || held.Status != migrationStatusRunning {
		return false, nil
	}
	held.TransactionID, held.TransactionDatabase = transactionID, database
	m.rows[projectID][id] = held
	return true, nil
}

func (m *MemoryMigrationHistoryStore) Heartbeat(_ context.Context, projectID, id string, at time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, ok := m.rows[projectID][id]
	if !ok || held.Status != migrationStatusRunning {
		return false, nil
	}
	held.HeartbeatAt = &domain.UTCTime{Time: at}
	m.rows[projectID][id] = held
	return true, nil
}

func (m *MemoryMigrationHistoryStore) ListRunning(context.Context) ([]domain.MigrationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var running []domain.MigrationRecord
	for _, project := range m.rows {
		for _, record := range project {
			if record.Status == migrationStatusRunning {
				running = append(running, record)
			}
		}
	}
	sort.Slice(running, func(i, j int) bool { return running[i].ID < running[j].ID })
	return running, nil
}
