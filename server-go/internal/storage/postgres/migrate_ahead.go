package postgres

import (
	"fmt"
	"strconv"
	"strings"
)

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
