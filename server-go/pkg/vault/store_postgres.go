package vault

import (
	"database/sql"
	"fmt"
)

// PostgresStore implements VaultStore using PostgreSQL.
// Tables: vault_barrier (singleton), vault_secrets (path → encrypted blob).
type PostgresStore struct {
	db *sql.DB
}

func NewPostgresStore(db *sql.DB) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) GetBarrier() ([]byte, []byte, error) {
	var barrier, meta []byte
	err := s.db.QueryRow(
		`SELECT encrypted_barrier, meta FROM vault_barrier WHERE id = 1`,
	).Scan(&barrier, &meta)
	if err == sql.ErrNoRows {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("get barrier: %w", err)
	}
	return barrier, meta, nil
}

func (s *PostgresStore) PutBarrierIfAbsent(encryptedBarrier, meta []byte) (bool, error) {
	result, err := s.db.Exec(
		`INSERT INTO vault_barrier (id, encrypted_barrier, meta) VALUES (1, $1, $2) ON CONFLICT (id) DO NOTHING`,
		encryptedBarrier, meta,
	)
	if err != nil {
		return false, fmt.Errorf("put barrier if absent: %w", err)
	}
	return rowWritten(result, "put barrier if absent")
}

func (s *PostgresStore) ReplaceBarrier(old, encryptedBarrier, meta []byte) (bool, error) {
	result, err := s.db.Exec(
		`UPDATE vault_barrier SET encrypted_barrier = $2, meta = $3 WHERE id = 1 AND encrypted_barrier = $1`,
		old, encryptedBarrier, meta,
	)
	if err != nil {
		return false, fmt.Errorf("replace barrier: %w", err)
	}
	return rowWritten(result, "replace barrier")
}

func rowWritten(result sql.Result, what string) (bool, error) {
	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return rows == 1, nil
}

func (s *PostgresStore) GetSecret(path string) ([]byte, error) {
	var data []byte
	err := s.db.QueryRow(
		`SELECT entry FROM vault_secrets WHERE path = $1`, path,
	).Scan(&data)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get secret: %w", err)
	}
	return data, nil
}

func (s *PostgresStore) PutSecret(path string, data []byte) error {
	_, err := s.db.Exec(
		`INSERT INTO vault_secrets (path, entry) VALUES ($1, $2)
		 ON CONFLICT (path) DO UPDATE SET entry = EXCLUDED.entry`,
		path, data,
	)
	if err != nil {
		return fmt.Errorf("put secret: %w", err)
	}
	return nil
}

func (s *PostgresStore) PutSecretIfAbsent(path string, data []byte) (bool, error) {
	result, err := s.db.Exec(
		`INSERT INTO vault_secrets (path, entry) VALUES ($1, $2) ON CONFLICT (path) DO NOTHING`,
		path, data,
	)
	if err != nil {
		return false, fmt.Errorf("put secret if absent: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("put secret if absent: %w", err)
	}
	return rows == 1, nil
}

func (s *PostgresStore) ReplaceSecretIf(path string, old, data []byte) (bool, error) {
	result, err := s.db.Exec(
		`UPDATE vault_secrets SET entry = $3 WHERE path = $1 AND entry = $2`,
		path, old, data,
	)
	if err != nil {
		return false, fmt.Errorf("replace secret if unchanged: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("replace secret if unchanged: %w", err)
	}
	return rows == 1, nil
}

func (s *PostgresStore) DeleteSecret(path string) error {
	_, err := s.db.Exec(`DELETE FROM vault_secrets WHERE path = $1`, path)
	if err != nil {
		return fmt.Errorf("delete secret: %w", err)
	}
	return nil
}

func (s *PostgresStore) DeletePrefix(prefix string) (int, error) {
	if prefix == "" {
		return 0, fmt.Errorf("DeletePrefix: empty prefix not allowed")
	}
	res, err := s.db.Exec(`DELETE FROM vault_secrets WHERE starts_with(path, $1)`, prefix)
	if err != nil {
		return 0, fmt.Errorf("delete prefix: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected: %w", err)
	}
	return int(n), nil
}

func (s *PostgresStore) ListSecrets(prefix string) ([]string, error) {
	var rows *sql.Rows
	var err error
	if prefix == "" {
		rows, err = s.db.Query(`SELECT path FROM vault_secrets ORDER BY path`)
	} else {
		rows, err = s.db.Query(`SELECT path FROM vault_secrets WHERE starts_with(path, $1) ORDER BY path`, prefix)
	}
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, fmt.Errorf("scan path: %w", err)
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

func (s *PostgresStore) Close() error {
	// Don't close the shared DB connection — it's owned by the platform store.
	return nil
}
