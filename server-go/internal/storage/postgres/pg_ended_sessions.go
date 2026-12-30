package postgres

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	// Rows go in one order, so two writers of the same ids cannot deadlock.
	recordEndedSessionsSQL = `INSERT INTO ended_sessions (project_id, session_id, expires_at)
		SELECT $1, id, $3 FROM (SELECT DISTINCT unnest($2::text[])::uuid AS id) AS listed ORDER BY id
		ON CONFLICT (project_id, session_id) DO UPDATE SET expires_at = GREATEST(ended_sessions.expires_at, EXCLUDED.expires_at)`
	// A bounded sweep that waits for no other writer.
	sweepEndedSessionsSQL = `DELETE FROM ended_sessions WHERE (project_id, session_id) IN
		(SELECT project_id, session_id FROM ended_sessions WHERE expires_at <= $1 LIMIT 5000 FOR UPDATE SKIP LOCKED)`
	endedSessionsSQL = `SELECT project_id, session_id::text, expires_at FROM ended_sessions WHERE expires_at > $1 ORDER BY session_id, project_id`
)

// RecordEndedSessions lists app sign-ins as over until expiresAt (EXC-1325), in
// one statement, and then sweeps the rows expired at now.
func (s *Store) RecordEndedSessions(ctx context.Context, projectID string, sessionIDs []string, expiresAt, now time.Time) error {
	if projectID == "" || expiresAt.IsZero() {
		return errors.New("ended sessions need their project and time")
	}
	if _, err := s.db.ExecContext(ctx, recordEndedSessionsSQL, projectID, pq.Array(sessionIDs), expiresAt.UTC()); err != nil {
		return err
	}
	// The sessions are listed: a sweep that fails is tried again by the next write.
	if _, err := s.db.ExecContext(ctx, sweepEndedSessionsSQL, now.UTC()); err != nil {
		log.Printf("WARN: expired ended sessions were not deleted: %v", err)
	}
	return nil
}

// EndedSessions lists the sign-ins whose rows have not expired at now.
func (s *Store) EndedSessions(ctx context.Context, now time.Time) ([]domain.EndedSession, error) {
	rows, err := s.db.QueryContext(ctx, endedSessionsSQL, now.UTC())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	listed := []domain.EndedSession{}
	for rows.Next() {
		var row domain.EndedSession
		if err := rows.Scan(&row.ProjectID, &row.SessionID, &row.ExpiresAt); err != nil {
			return nil, err
		}
		row.ExpiresAt = row.ExpiresAt.UTC()
		listed = append(listed, row)
	}
	return listed, rows.Err()
}
