package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/dbid"
)

// DatabaseKey resolves either spelling of a database id to its internal key with
// one primary-key lookup. found is false for an id no database holds.
func (s *Store) DatabaseKey(ctx context.Context, alias string) (string, bool, error) {
	var key string
	err := s.db.QueryRowContext(ctx, `SELECT database_key FROM database_aliases WHERE alias_id = $1`, alias).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("resolve database id: %w", err)
	}
	return key, true, nil
}

// DatabaseAliases lists up to limit db- ids with their keys, for a cache to start from.
func (s *Store) DatabaseAliases(ctx context.Context, limit int) ([]dbid.Alias, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT alias_id, database_key FROM database_aliases WHERE alias_id LIKE 'db-%' LIMIT $1`, limit)
	if err != nil {
		return nil, listError(err)
	}
	defer rows.Close()
	var aliases []dbid.Alias
	for rows.Next() {
		var alias dbid.Alias
		if err := rows.Scan(&alias.ID, &alias.Key); err != nil {
			return nil, listError(err)
		}
		aliases = append(aliases, alias)
	}
	if err := rows.Err(); err != nil {
		return nil, listError(err)
	}
	return aliases, nil
}

func listError(err error) error { return fmt.Errorf("list database ids: %w", err) }

// SetAliasListener is told the key of every database created or deleted, so a
// cache of resolved ids can drop what the change made stale.
func (s *Store) SetAliasListener(changed func(databaseKey string)) {
	s.aliasChanged.Store(&changed)
}

func (s *Store) notifyAliasChange(databaseKey string) {
	if changed := s.aliasChanged.Load(); changed != nil {
		(*changed)(databaseKey)
	}
}
