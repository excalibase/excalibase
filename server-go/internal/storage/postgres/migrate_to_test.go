//go:build integration

package postgres

import (
	"errors"

	"github.com/golang-migrate/migrate/v4"
)

// migrateTo moves the schema to version on a throwaway migrator, for tests
// that need the database as it was before a migration.
func (s *Store) migrateTo(version uint) error {
	m, err := newMigrator(s.databaseURL)
	if err != nil {
		return err
	}
	defer func() { _, _ = m.Close() }()
	return m.Migrate(version)
}

// migrateToLatest applies every migration the binary carries.
func (s *Store) migrateToLatest() error {
	m, err := newMigrator(s.databaseURL)
	if err != nil {
		return err
	}
	defer func() { _, _ = m.Close() }()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return err
	}
	return nil
}
