package handler

import (
	"sort"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// memoryParamGroups is the parameter-group store the handler tests run against; the real one is a
// Postgres table, tested in the postgres package.
type memoryParamGroups struct {
	mu     sync.Mutex
	groups map[string]*domain.ParameterGroup
}

func newMemoryParamGroups() *memoryParamGroups {
	return &memoryParamGroups{groups: map[string]*domain.ParameterGroup{}}
}

func (m *memoryParamGroups) Save(pg *domain.ParameterGroup) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.groups[pg.Name] = pg
	return nil
}

func (m *memoryParamGroups) FindByName(name string) (*domain.ParameterGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.groups[name], nil
}

func (m *memoryParamGroups) FindAll() ([]*domain.ParameterGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := make([]*domain.ParameterGroup, 0, len(m.groups))
	for _, pg := range m.groups {
		all = append(all, pg)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all, nil
}

func (m *memoryParamGroups) Delete(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.groups, name)
	return nil
}

func testMigrationHistory(legacyRoot string) *service.MigrationHistory {
	return service.NewMigrationHistory(service.NewMemoryMigrationHistoryStore(), legacyRoot)
}
