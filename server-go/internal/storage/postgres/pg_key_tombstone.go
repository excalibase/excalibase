package postgres

import (
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

// tombstoneConstraint is what the database names in the refusal of a key issued before.
const tombstoneConstraint = "database_key_tombstones_pkey"

// DatabaseKeyEverIssued reports whether any database ever held key. A read
// error is returned: an unreadable tombstone must never mean "not used".
func (s *Store) DatabaseKeyEverIssued(key string) (bool, error) {
	var found bool
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM database_key_tombstones WHERE database_key = $1)`, key).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("read the issued database keys: %w", err)
	}
	return found, nil
}

// mapInsertError names why a database row was refused: a key issued before, or a taken id.
func mapInsertError(err error) error {
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) {
		return err
	}
	switch {
	case pqErr.Constraint == tombstoneConstraint:
		return storage.ErrDatabaseKeyRetired
	case string(pqErr.Code) == uniqueViolation:
		return storage.ErrProjectExists
	}
	return err
}
