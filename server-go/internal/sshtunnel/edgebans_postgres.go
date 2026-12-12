package sshtunnel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/xidcursor"
	"github.com/lib/pq"
)

// DenyListPage is the most changed bans one pull serves; a pull with more
// behind its cursor gets a full snapshot instead.
const DenyListPage = 5000

// edgeBanActor is who an automatic edge ban names as its author.
const edgeBanActor = "system:sshbastion"

// Whole literal statements, not built from parts.
const (
	addFailuresSQL  = `INSERT INTO ssh_edge_failures (network, minute, failures) SELECT f.network, date_trunc('minute', $3::timestamptz), f.failures FROM unnest($1::text[], $2::bigint[]) AS f(network, failures) ON CONFLICT (network, minute) DO UPDATE SET failures = ssh_edge_failures.failures + EXCLUDED.failures`
	sumFailuresSQL  = `SELECT network, sum(failures)::bigint FROM ssh_edge_failures WHERE network = ANY($1) AND minute > date_trunc('minute', $2::timestamptz) - $3::interval GROUP BY network`
	loginFactsSQL   = `SELECT COALESCE(bool_or(s.client_ip::inet <<= $1::cidr AND k.created_at <= s.opened_at - $4::interval), false), count(*) FILTER (WHERE s.client_ip::inet <<= $1::cidr), count(DISTINCT s.user_id) FILTER (WHERE s.client_ip::inet <<= $1::cidr), count(*) FROM ssh_tunnel_sessions AS s LEFT JOIN ssh_keys AS k ON k.id = s.key_id WHERE s.opened_at > $2::timestamptz - $3::interval AND s.opened_at <= $2::timestamptz`
	lockEdgeBanSQL  = `SELECT ban_seconds, expires_at FROM ssh_edge_bans WHERE cidr = $1 FOR UPDATE`
	upsertEdgeBan   = `INSERT INTO ssh_edge_bans (cidr, reason, origin, note, created_by, created_at, expires_at, ban_seconds) VALUES ($1, 'failed_logins', 'auto', $2, $3, $4, $5, $6) ON CONFLICT (cidr) DO UPDATE SET reason = EXCLUDED.reason, origin = EXCLUDED.origin, note = EXCLUDED.note, created_by = EXCLUDED.created_by, created_at = EXCLUDED.created_at, expires_at = EXCLUDED.expires_at, ban_seconds = EXCLUDED.ban_seconds, hits = ssh_edge_bans.hits + 1`
	denyChangesSQL  = `SELECT m.watermark::text, b.cidr, b.expires_at FROM (SELECT pg_snapshot_xmin(pg_current_snapshot()) AS watermark) AS m LEFT JOIN LATERAL (SELECT cidr, expires_at FROM ssh_edge_bans WHERE change_xid >= $1::text::xid8 ORDER BY change_xid, cidr LIMIT $2) AS b ON true`
	denySnapshotSQL = `SELECT m.watermark::text, b.cidr, b.expires_at FROM (SELECT pg_snapshot_xmin(pg_current_snapshot()) AS watermark) AS m LEFT JOIN LATERAL (SELECT cidr, expires_at FROM ssh_edge_bans WHERE expires_at > now() ORDER BY cidr) AS b ON true`
)

// DenyEntry is one banned network as the bastion's copy holds it. An entry
// whose expiry has passed lifts the ban.
type DenyEntry struct {
	CIDR      string
	ExpiresAt time.Time
}

// DenyList answers one deny-list pull. A snapshot replaces the whole copy;
// otherwise the entries are changes to apply in order.
type DenyList struct {
	Cursor   string
	Snapshot bool
	Entries  []DenyEntry
}

// PostgresEdgeStore keeps failure counts and edge bans in the platform database.
type PostgresEdgeStore struct{ db *sql.DB }

// NewPostgresEdgeStore stores in db.
func NewPostgresEdgeStore(db *sql.DB) *PostgresEdgeStore { return &PostgresEdgeStore{db: db} }

// AddFailures adds the counts to the current minute and sums each network
// over the window, both in one transaction.
func (s *PostgresEdgeStore) AddFailures(ctx context.Context, failures map[netip.Prefix]int64, at time.Time, window time.Duration) (map[netip.Prefix]int64, error) {
	networks, counts := make([]string, 0, len(failures)), make([]int64, 0, len(failures))
	for network, count := range failures {
		networks, counts = append(networks, network.String()), append(counts, count)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin ssh edge failures: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, addFailuresSQL, pq.Array(networks), pq.Array(counts), at); err != nil {
		return nil, fmt.Errorf("add ssh edge failures: %w", err)
	}
	sums, err := sumFailures(ctx, tx, networks, at, window)
	if err != nil {
		return nil, err
	}
	return sums, tx.Commit()
}

func sumFailures(ctx context.Context, tx *sql.Tx, networks []string, at time.Time, window time.Duration) (map[netip.Prefix]int64, error) {
	rows, err := tx.QueryContext(ctx, sumFailuresSQL, pq.Array(networks), at, interval(window))
	if err != nil {
		return nil, fmt.Errorf("sum ssh edge failures: %w", err)
	}
	defer rows.Close()
	sums := map[netip.Prefix]int64{}
	for rows.Next() {
		var network string
		var sum int64
		if err := rows.Scan(&network, &sum); err != nil {
			return nil, fmt.Errorf("scan ssh edge failures: %w", err)
		}
		prefix, err := netip.ParsePrefix(network)
		if err != nil {
			return nil, fmt.Errorf("ssh edge failures: stored network %q: %w", network, err)
		}
		sums[prefix] = sum
	}
	return sums, rows.Err()
}

// interval writes a duration as a Postgres interval in whole seconds.
func interval(d time.Duration) string { return fmt.Sprintf("%d seconds", int64(d/time.Second)) }

// LoginFacts reads the logins within the exemption window: whether one from
// network used a key old enough, how many came from it and from how many
// users, and how many came in all.
func (s *PostgresEdgeStore) LoginFacts(ctx context.Context, network netip.Prefix, now time.Time, rules domain.SSHEdgeBanRules) (domain.SSHEdgeFacts, error) {
	var facts domain.SSHEdgeFacts
	err := s.db.QueryRowContext(ctx, loginFactsSQL, network.String(), now, interval(rules.ExemptWithin), interval(rules.ExemptKeyAge)).
		Scan(&facts.QualifyingLogin, &facts.NetworkLogins, &facts.NetworkUsers, &facts.TotalLogins)
	if err != nil {
		return domain.SSHEdgeFacts{}, fmt.Errorf("read ssh login facts: %w", err)
	}
	return facts, nil
}

// PlaceEdgeBan bans network for the rules' next length, under a row lock, so
// two replicas judging the same address place one ban.
func (s *PostgresEdgeStore) PlaceEdgeBan(ctx context.Context, network netip.Prefix, note string, now time.Time, rules domain.SSHEdgeBanRules) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin ssh edge ban: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	previous, err := lockPreviousBan(ctx, tx, network)
	if err != nil {
		return false, err
	}
	if previous != nil && now.Before(previous.ExpiresAt) {
		return false, nil
	}
	length := rules.NextBan(previous, now)
	if _, err := tx.ExecContext(ctx, upsertEdgeBan, network.String(), note, edgeBanActor, now, now.Add(length), int64(length/time.Second)); err != nil {
		return false, fmt.Errorf("write ssh edge ban: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit ssh edge ban: %w", err)
	}
	return true, nil
}

func lockPreviousBan(ctx context.Context, tx *sql.Tx, network netip.Prefix) (*domain.SSHEdgePreviousBan, error) {
	var seconds int64
	var expires time.Time
	err := tx.QueryRowContext(ctx, lockEdgeBanSQL, network.String()).Scan(&seconds, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read ssh edge ban: %w", err)
	}
	return &domain.SSHEdgePreviousBan{Length: time.Duration(seconds) * time.Second, ExpiresAt: expires}, nil
}

// DenyAfter serves the bans changed since the after watermark, or every ban
// in force when after is empty, not ours, ahead of the database, or too far
// behind. Changes carry lapsed bans too, so the bastion drops them.
func (s *PostgresEdgeStore) DenyAfter(ctx context.Context, after string) (DenyList, error) {
	page, err := xidcursor.Pull(ctx, after, DenyListPage,
		func(ctx context.Context, from string, limit int) (uint64, []DenyEntry, error) {
			return s.readDeny(ctx, denyChangesSQL, from, limit)
		},
		func(ctx context.Context) (uint64, []DenyEntry, error) { return s.readDeny(ctx, denySnapshotSQL) })
	if err != nil {
		return DenyList{}, err
	}
	return DenyList{Cursor: page.Cursor, Snapshot: page.Snapshot, Entries: page.Rows}, nil
}

func (s *PostgresEdgeStore) readDeny(ctx context.Context, query string, args ...any) (uint64, []DenyEntry, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, nil, fmt.Errorf("read ssh deny-list: %w", err)
	}
	defer rows.Close()
	var watermark uint64
	entries := []DenyEntry{}
	for rows.Next() {
		var cidr sql.NullString
		var expires sql.NullTime
		if err := rows.Scan(&watermark, &cidr, &expires); err != nil {
			return 0, nil, fmt.Errorf("scan ssh deny-list: %w", err)
		}
		if cidr.Valid {
			entries = append(entries, DenyEntry{CIDR: cidr.String, ExpiresAt: expires.Time.UTC()})
		}
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("read ssh deny-list: %w", err)
	}
	return watermark, entries, nil
}
