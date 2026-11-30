package service

import (
	"context"
	"sort"
	"sync"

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
