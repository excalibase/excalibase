package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.DBAddressPoolStore = (*Store)(nil)

// GetDatabaseAddressPool reads the pool from the project's postgres row; no
// row is the default pool. See storage.DBAddressPoolStore.
func (s *Store) GetDatabaseAddressPool(ctx context.Context, projectID string) (domain.DBAddressPool, error) {
	var pool string
	err := s.db.QueryRowContext(ctx,
		`SELECT address_pool FROM database_endpoints WHERE project_id = $1 AND role = 'postgres'`, projectID).Scan(&pool)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.DBAddressPoolDefault, nil
	}
	if err != nil {
		return "", fmt.Errorf("read database address pool: %w", err)
	}
	return domain.DBAddressPool(pool), nil
}

// SetDatabaseAddressPool writes the pool on every one of the project's rows,
// so a DocumentDB project's two holdings never disagree.
func (s *Store) SetDatabaseAddressPool(ctx context.Context, projectID string, pool domain.DBAddressPool) error {
	if !pool.Valid() {
		return fmt.Errorf("set database address pool: unknown pool %q", pool)
	}
	result, err := s.db.ExecContext(ctx,
		`UPDATE database_endpoints SET address_pool = $2, updated_at = NOW() WHERE project_id = $1`, projectID, string(pool))
	if err != nil {
		return fmt.Errorf("set database address pool: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("set database address pool: %w", err)
	}
	if changed == 0 {
		return storage.ErrNoDatabaseEndpointRow
	}
	return nil
}

// ListIsolatedDatabases names every project on the quarantine pool.
func (s *Store) ListIsolatedDatabases(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT project_id FROM database_endpoints WHERE role = 'postgres' AND address_pool = $1 ORDER BY project_id`,
		string(domain.DBAddressPoolQuarantine))
	if err != nil {
		return nil, fmt.Errorf("list isolated databases: %w", err)
	}
	defer rows.Close()
	projects := []string{}
	for rows.Next() {
		var projectID string
		if err := rows.Scan(&projectID); err != nil {
			return nil, fmt.Errorf("list isolated databases: %w", err)
		}
		projects = append(projects, projectID)
	}
	return projects, rows.Err()
}
