//go:build integration || live

package postgres

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"sync"
)

// SeedContainerDefaultsForTests gives a row that a test SEEDS with no container a container of its own. It fires only on the seed connection (SeedDB,
// application_name test-seed), so every write made by the code under test still has to name its container, and one that forgets fails the test.
func (s *Store) SeedContainerDefaultsForTests() error {
	if _, err := s.db.Exec(`CREATE OR REPLACE FUNCTION test_seed_container() RETURNS text AS $$
DECLARE made text := container_mint_id();
BEGIN
    INSERT INTO projects (id, org_id, native) VALUES (made, '', FALSE);
    RETURN made;
END;
$$ LANGUAGE plpgsql`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE OR REPLACE FUNCTION test_seed_container_id() RETURNS trigger AS $$
BEGIN
    IF NEW.container_id IS NOT NULL OR current_setting('application_name', true) <> 'test-seed' THEN
        RETURN NEW;
    END IF;
    IF TG_TABLE_NAME = 'database_instances' THEN
        NEW.container_id := test_seed_container();
        UPDATE projects SET org_id = COALESCE(NEW.org_id, ''), owner_id = COALESCE(NEW.owner_id, ''), name = COALESCE(NEW.project_name, ''),
            namespace = COALESCE(NEW.namespace, ''), legacy_id = NEW.project_id WHERE id = NEW.container_id
            AND NOT EXISTS (SELECT 1 FROM projects WHERE legacy_id = NEW.project_id);
    ELSE
        SELECT d.container_id INTO NEW.container_id FROM database_instances d WHERE d.project_id = NEW.project_id;
        IF NEW.container_id IS NULL THEN
            NEW.container_id := test_seed_container();
        END IF;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql`); err != nil {
		return err
	}
	for _, table := range append([]string{testDatabaseTable}, ConstrainedContainerTables()...) {
		if _, err := s.db.Exec(fmt.Sprintf(`DROP TRIGGER IF EXISTS test_seed_container_id ON %[1]s; CREATE TRIGGER test_seed_container_id BEFORE INSERT ON %[1]s FOR EACH ROW EXECUTE FUNCTION test_seed_container_id()`, table)); err != nil { //nolint:gosec // the table is from the fixed classification
			return err
		}
	}
	return nil
}

// DropContainerDefaultsForTests removes what SeedContainerDefaultsForTests added, as in production.
func (s *Store) DropContainerDefaultsForTests() error {
	for _, table := range append([]string{testDatabaseTable}, ConstrainedContainerTables()...) {
		if _, err := s.db.Exec(fmt.Sprintf(`DROP TRIGGER IF EXISTS test_seed_container_id ON %s`, table)); err != nil { //nolint:gosec // the table is from the fixed classification
			return err
		}
	}
	return nil
}

const (
	testPlatformDriver = "postgres"
	testDatabaseTable  = "database_instances"
)

var seedPools sync.Map

// SeedDB is a second connection pool for test seed statements only. The container default applies to it and to no other connection.
func (s *Store) SeedDB() (*sql.DB, error) {
	if pool, ok := seedPools.Load(s); ok {
		return pool.(*sql.DB), nil
	}
	parsed, err := url.Parse(s.databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse the database url: %w", err)
	}
	query := parsed.Query()
	query.Set("application_name", "test-seed")
	parsed.RawQuery = query.Encode()
	pool, err := sql.Open(testPlatformDriver, parsed.String())
	if err != nil {
		return nil, fmt.Errorf("open the seed pool: %w", err)
	}
	seedPools.Store(s, pool)
	return pool, nil
}

// CloseForTests closes the store and the seed pool opened on it.
func (s *Store) CloseForTests() error {
	var seeds error
	if pool, opened := seedPools.LoadAndDelete(s); opened {
		seeds = pool.(*sql.DB).Close()
	}
	return errors.Join(seeds, s.Close())
}
