package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/golang-migrate/migrate/v4"
)

// migrationRunner is the part of *migrate.Migrate that startup uses.
type migrationRunner interface {
	Version() (uint, bool, error)
	Up() error
}

// latestKnownMigration is the highest version embedded in this binary.
func latestKnownMigration() (uint, error) {
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return 0, fmt.Errorf("read embedded migrations: %w", err)
	}
	var latest uint
	for _, entry := range entries {
		prefix, _, found := strings.Cut(entry.Name(), "_")
		if !found {
			continue
		}
		version, err := strconv.ParseUint(prefix, 10, 32)
		if err != nil {
			return 0, fmt.Errorf("migration %s has no numeric version: %w", entry.Name(), err)
		}
		latest = max(latest, uint(version))
	}
	return latest, nil
}

// schemaAheadOfBinary reports a clean schema newer than this binary knows, as
// after a rollback. golang-migrate cannot step from a version it has no file
// for, so the caller must not run Up. A dirty schema is never "ahead": a half
// applied migration needs an operator, whatever its number.
func schemaAheadOfBinary(current uint, dirty bool, latest uint) bool {
	return !dirty && current > latest
}

// refuseBelowFloor stops a binary the schema has left behind: a contract
// migration removed something this release still reads.
func refuseBelowFloor(latest, floor uint) error {
	if latest >= floor {
		return nil
	}
	return fmt.Errorf("this release knows migrations up to %d, but the database requires a release that knows %d or newer (a later release removed what this one uses); run a newer release", latest, floor)
}

// applyMigrations brings the schema up to this binary, or accepts one that is
// already newer (a rollback) as long as the compatibility floor allows it.
func applyMigrations(m migrationRunner, latest uint, floor func() (uint, error)) error {
	current, ahead, err := schemaAhead(m, latest)
	if err != nil {
		return err
	}
	if !ahead {
		upErr := m.Up()
		if upErr == nil || errors.Is(upErr, migrate.ErrNoChange) {
			return nil
		}
		// A newer release can migrate between the check and Up (a pod
		// restarting during a rolling deploy); look again before failing.
		current, ahead, err = schemaAhead(m, latest)
		if err != nil || !ahead {
			return fmt.Errorf("migration up: %w", upErr)
		}
	}
	required, err := floor()
	if err != nil {
		return fmt.Errorf("read compatibility floor: %w", err)
	}
	if err := refuseBelowFloor(latest, required); err != nil {
		return err
	}
	log.Printf("WARN: schema is at migration %d, newer than this binary's %d; starting without migrating (rolled back?)", current, latest)
	return nil
}

// schemaAhead reports a schema newer than this binary, and its version: a
// rollback runs the older binary on it. Migrations only expand until a
// contract step raises the floor (OPERATOR.md 7.1), so the older binary works
// on it as is.
func schemaAhead(m migrationRunner, latest uint) (uint, bool, error) {
	current, dirty, err := m.Version()
	if errors.Is(err, migrate.ErrNilVersion) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("migration version: %w", err)
	}
	return current, schemaAheadOfBinary(current, dirty, latest), nil
}

// compatFloor reads the oldest migration a binary may know. A database from
// before the floor existed has no table, and a table without a row has none.
func compatFloor(ctx context.Context, db *sql.DB) (uint, error) {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('schema_compat') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return 0, err
	}
	var floor uint
	err := db.QueryRowContext(ctx, `SELECT min_binary_migration FROM schema_compat`).Scan(&floor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return floor, err
}
