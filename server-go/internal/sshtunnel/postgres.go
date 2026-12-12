package sshtunnel

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/lib/pq"
)

// eventLockSpace and eventLockKey name the one advisory lock every replica
// takes to count and fill the current minute's auth event rows, so the cap is
// exact however many replicas report at once.
const (
	eventLockSpace = 9661
	eventLockKey   = 1
)

// Whole literal statements, not built from parts.
const (
	insertSessionSQL = `INSERT INTO ssh_tunnel_sessions (id, key_id, key_fingerprint, user_id, user_email_copy, project_id, engine, port, client_ip) VALUES ($1, $2, $3, $4, COALESCE((SELECT email FROM users WHERE id = $4), ''), $5, $6, $7, $8)`
	keyUsedSQL       = `UPDATE ssh_keys SET last_used_at = now(), last_used_ip = $2 WHERE id = $1`
	sessionsSQL      = `SELECT id, key_id, key_fingerprint, user_id, project_id, engine, port, client_ip, closed_at IS NOT NULL FROM ssh_tunnel_sessions WHERE id = ANY($1)`
	openInScopeSQL   = `SELECT id, key_id, key_fingerprint, user_id, project_id, engine, port, client_ip, closed FROM (SELECT id, key_id, key_fingerprint, user_id, project_id, engine, port, client_ip, closed_at IS NOT NULL AS closed, opened_at FROM ssh_tunnel_sessions WHERE closed_at IS NULL AND ($1 OR ($2 <> '' AND key_id = $2) OR ($3 <> '' AND user_id = $3) OR ($4 <> '' AND project_id = $4) OR ($5 <> '' AND project_id IN (SELECT i.project_id FROM database_instances i JOIN orgs o ON o.id = i.org_id WHERE o.owner_id = $5))) UNION ALL SELECT id, key_id, key_fingerprint, user_id, project_id, engine, port, client_ip, closed_at IS NOT NULL AS closed, opened_at FROM ssh_tunnel_sessions WHERE closed_at > now() - interval '1 minute' AND close_reason LIKE 'recheck:%' AND ($1 OR ($2 <> '' AND key_id = $2) OR ($3 <> '' AND user_id = $3) OR ($4 <> '' AND project_id = $4) OR ($5 <> '' AND project_id IN (SELECT i.project_id FROM database_instances i JOIN orgs o ON o.id = i.org_id WHERE o.owner_id = $5)))) AS in_scope ORDER BY opened_at LIMIT 5000`
	markCheckedSQL   = `UPDATE ssh_tunnel_sessions SET checked_at = now() WHERE id = ANY($1) AND closed_at IS NULL`
	closeSessionsSQL = `UPDATE ssh_tunnel_sessions AS s SET closed_at = COALESCE(s.closed_at, now()), close_reason = CASE WHEN s.closed_at IS NULL THEN c.reason ELSE s.close_reason END, bytes_in = GREATEST(s.bytes_in, c.bytes_in), bytes_out = GREATEST(s.bytes_out, c.bytes_out) FROM unnest($1::text[], $2::bigint[], $3::bigint[], $4::text[]) AS c(id, bytes_in, bytes_out, reason) WHERE s.id = c.id`
	lockEventsSQL    = `SELECT pg_advisory_xact_lock($1, $2)`
	countEventsSQL   = `SELECT count(*) FROM ssh_auth_events WHERE recorded_at >= date_trunc('minute', clock_timestamp())`
	insertEventsSQL  = `INSERT INTO ssh_auth_events (ts, recorded_at, outcome, reason, key_id, user_id, fingerprint, client_ip, count) SELECT e.ts, clock_timestamp(), e.outcome, e.reason, NULLIF(e.key_id, ''), NULLIF(e.user_id, ''), NULLIF(e.fingerprint, ''), e.client_ip, e.count FROM unnest($1::timestamptz[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::int[]) AS e(ts, outcome, reason, key_id, user_id, fingerprint, client_ip, count)`
	suspendKeysSQL   = `INSERT INTO ssh_key_suspensions (key_id, suspended_until) SELECT k.key_id, k.until FROM unnest($1::text[], $2::timestamptz[]) AS k(key_id, until) ON CONFLICT (key_id) DO UPDATE SET suspended_until = GREATEST(ssh_key_suspensions.suspended_until, EXCLUDED.suspended_until)`
	keySuspendedSQL  = `SELECT EXISTS (SELECT 1 FROM ssh_key_suspensions WHERE key_id = $1 AND suspended_until > $2)`
	overflowSQL      = `INSERT INTO ssh_auth_event_overflow (minute, dropped) VALUES (date_trunc('minute', clock_timestamp()), $1) ON CONFLICT (minute) DO UPDATE SET dropped = ssh_auth_event_overflow.dropped + EXCLUDED.dropped`
)

// PostgresStore keeps sessions and auth events in the platform database.
type PostgresStore struct{ db *sql.DB }

var _ Store = (*PostgresStore)(nil)

// NewPostgresStore stores in db.
func NewPostgresStore(db *sql.DB) *PostgresStore { return &PostgresStore{db: db} }

// OpenSession writes the row and the key's last use in one transaction.
func (s *PostgresStore) OpenSession(ctx context.Context, session Session) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ssh session: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, insertSessionSQL, session.ID, session.KeyID, session.Fingerprint, session.UserID,
		session.ProjectID, string(session.Engine), session.Port, session.ClientIP); err != nil {
		return fmt.Errorf("write ssh session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, keyUsedSQL, session.KeyID, session.ClientIP); err != nil {
		return fmt.Errorf("mark ssh key used: %w", err)
	}
	return tx.Commit()
}

// Sessions reads the named sessions; an id with no row is left out.
func (s *PostgresStore) Sessions(ctx context.Context, ids []string) ([]SessionState, error) {
	rows, err := s.db.QueryContext(ctx, sessionsSQL, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("read ssh sessions: %w", err)
	}
	return scanSessions(rows)
}

// scanSessions reads session rows and closes them.
func scanSessions(rows *sql.Rows) ([]SessionState, error) {
	defer rows.Close()
	var out []SessionState
	for rows.Next() {
		var state SessionState
		var engine string
		if err := rows.Scan(&state.ID, &state.KeyID, &state.Fingerprint, &state.UserID, &state.ProjectID, &engine,
			&state.Port, &state.ClientIP, &state.Closed); err != nil {
			return nil, fmt.Errorf("scan ssh session: %w", err)
		}
		state.Engine = domain.SSHEngine(engine)
		out = append(out, state)
	}
	return out, rows.Err()
}

// OpenSessionsIn reads the open sessions the scope reaches, and those a recheck
// closed in the last minute (another replica heard the same change first and
// this one's bastion still has to be told), oldest first and at most 5000: what
// is left waits for the periodic recheck.
func (s *PostgresStore) OpenSessionsIn(ctx context.Context, scope Scope) ([]SessionState, error) {
	rows, err := s.db.QueryContext(ctx, openInScopeSQL, scope.All, scope.KeyID, scope.UserID, scope.ProjectID, scope.OwnerID)
	if err != nil {
		return nil, fmt.Errorf("read open ssh sessions: %w", err)
	}
	return scanSessions(rows)
}

// MarkChecked records that a recheck found these open sessions still allowed.
func (s *PostgresStore) MarkChecked(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, markCheckedSQL, pq.Array(ids)); err != nil {
		return fmt.Errorf("mark ssh sessions checked: %w", err)
	}
	return nil
}

// CloseSessions records closes; the first close wins its time and reason and
// byte counts only grow, so a late or repeated report changes no history.
func (s *PostgresStore) CloseSessions(ctx context.Context, closes []Close) error {
	if len(closes) == 0 {
		return nil
	}
	ids, reasons := make([]string, len(closes)), make([]string, len(closes))
	in, out := make([]int64, len(closes)), make([]int64, len(closes))
	for i, c := range closes {
		ids[i], in[i], out[i], reasons[i] = c.SessionID, c.BytesIn, c.BytesOut, c.Reason
	}
	if _, err := s.db.ExecContext(ctx, closeSessionsSQL, pq.Array(ids), pq.Array(in), pq.Array(out), pq.Array(reasons)); err != nil {
		return fmt.Errorf("close ssh sessions: %w", err)
	}
	return nil
}

// RecordAuthEvents stores what fits under the current minute's cap and adds
// the attempts the rest count to that minute's overflow, under one lock.
func (s *PostgresStore) RecordAuthEvents(ctx context.Context, events []AuthEvent, perMinute int) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin ssh auth events: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, lockEventsSQL, eventLockSpace, eventLockKey); err != nil {
		return 0, fmt.Errorf("lock ssh auth events: %w", err)
	}
	var recorded int
	if err := tx.QueryRowContext(ctx, countEventsSQL).Scan(&recorded); err != nil {
		return 0, fmt.Errorf("count ssh auth events: %w", err)
	}
	room := min(max(perMinute-recorded, 0), len(events))
	if err := insertEvents(ctx, tx, events[:room]); err != nil {
		return 0, err
	}
	dropped := countedIn(events[room:])
	if dropped > 0 {
		if _, err := tx.ExecContext(ctx, overflowSQL, dropped); err != nil {
			return 0, fmt.Errorf("count dropped ssh auth events: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit ssh auth events: %w", err)
	}
	return dropped, nil
}

// countedIn is how many attempts the rows count; a folded row counts many.
func countedIn(events []AuthEvent) int {
	total := 0
	for _, event := range events {
		total += event.Count
	}
	return total
}

func insertEvents(ctx context.Context, tx *sql.Tx, events []AuthEvent) error {
	if len(events) == 0 {
		return nil
	}
	n := len(events)
	at := make([]time.Time, n)
	outcome, reason, keyID, userID, fingerprint, clientIP := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	count := make([]int64, n)
	for i, e := range events {
		at[i], outcome[i], reason[i], keyID[i], userID[i] = e.At, e.Outcome, e.Reason, e.KeyID, e.UserID
		fingerprint[i], clientIP[i], count[i] = e.Fingerprint, e.ClientIP, int64(e.Count)
	}
	_, err := tx.ExecContext(ctx, insertEventsSQL, pq.Array(at), pq.Array(outcome), pq.Array(reason), pq.Array(keyID),
		pq.Array(userID), pq.Array(fingerprint), pq.Array(clientIP), pq.Array(count))
	if err != nil {
		return fmt.Errorf("write ssh auth events: %w", err)
	}
	return nil
}

// Retention is how long rows are kept, and how long an open session may go
// unseen by any recheck before it is closed as lost.
type Retention struct {
	Sessions  time.Duration
	Events    time.Duration
	Closures  time.Duration
	LostAfter time.Duration
	// EdgeBans are kept this long after they end, for doubling a repeat;
	// EdgeFailures this long after their minute, well past any ban window.
	EdgeBans     time.Duration
	EdgeFailures time.Duration
}

// DefaultRetention keeps sessions 90 days, auth events 14 days and pushed
// closures an hour (a poll further behind is told to recheck), and closes
// a session no recheck has seen for 5 minutes (the bastion rechecks every 30
// seconds and drops its tunnels after three misses). An ended edge ban is
// kept 14 days, failure counts one hour.
func DefaultRetention() Retention {
	return Retention{Sessions: 90 * 24 * time.Hour, Events: 14 * 24 * time.Hour, Closures: time.Hour, LostAfter: 5 * time.Minute,
		EdgeBans: domain.DefaultSSHEdgeBanRules().Keep, EdgeFailures: time.Hour}
}

// Purged counts what one purge removed or closed.
type Purged struct {
	Sessions       int64
	Events         int64
	Closures       int64
	Lost           int64
	EdgeBans       int64
	EdgeFailures   int64
	KeySuspensions int64
}

const (
	purgeSessionsSQL = `DELETE FROM ssh_tunnel_sessions WHERE id IN (SELECT id FROM ssh_tunnel_sessions WHERE opened_at < $1 ORDER BY opened_at LIMIT $2)`
	purgeEventsSQL   = `DELETE FROM ssh_auth_events WHERE id IN (SELECT id FROM ssh_auth_events WHERE recorded_at < $1 ORDER BY recorded_at LIMIT $2)`
	purgeOverflowSQL = `DELETE FROM ssh_auth_event_overflow WHERE minute < $1`
	closeLostSQL     = `UPDATE ssh_tunnel_sessions SET closed_at = $2, close_reason = 'lost' WHERE closed_at IS NULL AND checked_at < $1`
	purgeEdgeBansSQL = `DELETE FROM ssh_edge_bans WHERE cidr IN (SELECT cidr FROM ssh_edge_bans WHERE expires_at < $1 ORDER BY expires_at LIMIT $2)`
	purgeSuspendSQL  = `DELETE FROM ssh_key_suspensions WHERE key_id IN (SELECT key_id FROM ssh_key_suspensions WHERE suspended_until < $1 ORDER BY suspended_until LIMIT $2)`
	purgeFailureSQL  = `DELETE FROM ssh_edge_failures WHERE (network, minute) IN (SELECT network, minute FROM ssh_edge_failures WHERE minute < $1 ORDER BY minute LIMIT $2)`

	purgeBatch      = 1000
	purgeMaxBatches = 100
)

// Purge deletes rows past their retention, in bounded batches, and closes
// sessions no recheck has seen, whose close report was lost.
func (s *PostgresStore) Purge(ctx context.Context, now time.Time, keep Retention) (Purged, error) {
	var purged Purged
	var err error
	if purged.Lost, err = s.exec(ctx, closeLostSQL, now.Add(-keep.LostAfter), now); err != nil {
		return purged, fmt.Errorf("close lost ssh sessions: %w", err)
	}
	if purged.Sessions, err = s.deleteInBatches(ctx, purgeSessionsSQL, now.Add(-keep.Sessions)); err != nil {
		return purged, fmt.Errorf("purge ssh sessions: %w", err)
	}
	if purged.Events, err = s.deleteInBatches(ctx, purgeEventsSQL, now.Add(-keep.Events)); err != nil {
		return purged, fmt.Errorf("purge ssh auth events: %w", err)
	}
	if _, err = s.exec(ctx, purgeOverflowSQL, now.Add(-keep.Events)); err != nil {
		return purged, fmt.Errorf("purge ssh auth event overflow: %w", err)
	}
	if purged.Closures, err = s.purgeClosures(ctx, now.Add(-keep.Closures)); err != nil {
		return purged, fmt.Errorf("purge ssh closures: %w", err)
	}
	if purged.EdgeBans, err = s.deleteInBatches(ctx, purgeEdgeBansSQL, now.Add(-keep.EdgeBans)); err != nil {
		return purged, fmt.Errorf("purge ssh edge bans: %w", err)
	}
	if purged.EdgeFailures, err = s.deleteInBatches(ctx, purgeFailureSQL, now.Add(-keep.EdgeFailures)); err != nil {
		return purged, fmt.Errorf("purge ssh edge failures: %w", err)
	}
	if purged.KeySuspensions, err = s.deleteInBatches(ctx, purgeSuspendSQL, now); err != nil {
		return purged, fmt.Errorf("purge ssh key suspensions: %w", err)
	}
	return purged, nil
}

func (s *PostgresStore) deleteInBatches(ctx context.Context, statement string, before time.Time) (int64, error) {
	var total int64
	for range purgeMaxBatches {
		n, err := s.exec(ctx, statement, before, purgeBatch)
		if err != nil {
			return total, err
		}
		total += n
		if n < purgeBatch {
			break
		}
	}
	return total, nil
}

func (s *PostgresStore) exec(ctx context.Context, statement string, args ...any) (int64, error) {
	result, err := s.db.ExecContext(ctx, statement, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// SuspendKeys refuses each key until its time, keeping a longer suspension.
// A map names each key once, which the upsert needs.
func (s *PostgresStore) SuspendKeys(ctx context.Context, untils map[string]time.Time) error {
	keyIDs := make([]string, 0, len(untils))
	ends := make([]time.Time, 0, len(untils))
	for keyID, until := range untils {
		keyIDs = append(keyIDs, keyID)
		ends = append(ends, until)
	}
	if _, err := s.db.ExecContext(ctx, suspendKeysSQL, pq.Array(keyIDs), pq.Array(ends)); err != nil {
		return fmt.Errorf("suspend ssh keys: %w", err)
	}
	return nil
}

// KeySuspended reports a suspension of keyID in force at now.
func (s *PostgresStore) KeySuspended(ctx context.Context, keyID string, now time.Time) (bool, error) {
	var suspended bool
	if err := s.db.QueryRowContext(ctx, keySuspendedSQL, keyID, now).Scan(&suspended); err != nil {
		return false, fmt.Errorf("read ssh key suspension: %w", err)
	}
	return suspended, nil
}
