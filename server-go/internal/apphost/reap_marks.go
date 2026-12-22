package apphost

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ReapMark says when the reaper first found a secret entry unreferenced, and a salted fingerprint of the value it
// found, so a value written again afterwards is told apart from the one that was marked.
type ReapMark struct {
	Since  time.Time
	Salt   string
	Digest string
}

// ReapMarks keeps the marks. They are the platform's own rows, never vault entries: no vault listing or read
// can show them.
type ReapMarks interface {
	// Get is nil, nil for a path with no mark.
	Get(projectID, appID, path string) (*ReapMark, error)
	Put(projectID, appID, path string, mark ReapMark) error
	Delete(projectID, appID, path string) error
}

// PostgresReapMarks keeps the marks in app_secret_reap_marks; a mark goes with its app.
type PostgresReapMarks struct{ db *sql.DB }

func NewPostgresReapMarks(db *sql.DB) *PostgresReapMarks { return &PostgresReapMarks{db: db} }

func (s *PostgresReapMarks) Get(projectID, appID, path string) (*ReapMark, error) {
	var mark ReapMark
	err := s.db.QueryRow(`SELECT since, salt, digest FROM app_secret_reap_marks WHERE project_id = $1 AND app_id = $2 AND path = $3`,
		projectID, appID, path).Scan(&mark.Since, &mark.Salt, &mark.Digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the reap mark: %w", err)
	}
	return &mark, nil
}

func (s *PostgresReapMarks) Put(projectID, appID, path string, mark ReapMark) error {
	_, err := s.db.Exec(`INSERT INTO app_secret_reap_marks (project_id, app_id, path, since, salt, digest) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (project_id, app_id, path) DO UPDATE SET since = EXCLUDED.since, salt = EXCLUDED.salt, digest = EXCLUDED.digest`,
		projectID, appID, path, mark.Since, mark.Salt, mark.Digest)
	if err != nil {
		return fmt.Errorf("write the reap mark: %w", err)
	}
	return nil
}

func (s *PostgresReapMarks) Delete(projectID, appID, path string) error {
	if _, err := s.db.Exec(`DELETE FROM app_secret_reap_marks WHERE project_id = $1 AND app_id = $2 AND path = $3`, projectID, appID, path); err != nil {
		return fmt.Errorf("delete the reap mark: %w", err)
	}
	return nil
}
