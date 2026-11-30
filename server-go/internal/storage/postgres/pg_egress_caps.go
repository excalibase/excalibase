package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/egresscap"
)

// RecordCap stores an owner's passing of its monthly egress allowance and
// answers whether this is the first time this month. A repeat changes nothing:
// the mail and the throttle are decided once per owner and month.
func (s *Store) RecordCap(ctx context.Context, c egresscap.Cap) (bool, error) {
	result, err := s.db.ExecContext(ctx, `INSERT INTO egress_caps (owner_id, month, project_id, project_name, org_id, tier, tx_bytes, cap_bytes, throttle_bps)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (owner_id, month) DO NOTHING`,
		c.OwnerID, c.Month.UTC(), c.ProjectID, c.ProjectName, c.OrgID, c.Tier, c.TxBytes, c.CapBytes, c.ThrottleBps)
	if err != nil {
		return false, fmt.Errorf("record egress cap: %w", err)
	}
	rows, err := result.RowsAffected()
	return rows > 0, err
}

// ProjectOverEgressCap says whether the project's owner was capped in the calendar month starting at
// month. The owner is the project's organisation's owner now, so a project created after the cap is capped too.
func (s *Store) ProjectOverEgressCap(ctx context.Context, projectID string, month time.Time) (bool, error) {
	var capped bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM database_instances di
		JOIN orgs o ON o.id = di.org_id
		JOIN egress_caps c ON c.owner_id = o.owner_id AND c.month = $2
		WHERE di.project_id = $1)`, projectID, month.UTC()).Scan(&capped)
	if err != nil {
		return false, fmt.Errorf("read egress cap: %w", err)
	}
	return capped, nil
}

// UnnotifiedCaps lists the caps of a month whose owner is neither mailed nor given up on.
func (s *Store) UnnotifiedCaps(ctx context.Context, month time.Time) ([]egresscap.Cap, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT owner_id, project_id, project_name, org_id, tier, month, tx_bytes, cap_bytes, throttle_bps,
		notice_attempts, last_notice_attempt
		FROM egress_caps WHERE month = $1 AND notified_at IS NULL AND NOT notice_given_up ORDER BY capped_at, owner_id`, month.UTC())
	if err != nil {
		return nil, fmt.Errorf("unnotified egress caps: %w", err)
	}
	defer rows.Close()
	var out []egresscap.Cap
	for rows.Next() {
		var c egresscap.Cap
		var last sql.NullTime
		if err := rows.Scan(&c.OwnerID, &c.ProjectID, &c.ProjectName, &c.OrgID, &c.Tier, &c.Month, &c.TxBytes, &c.CapBytes, &c.ThrottleBps,
			&c.Attempts, &last); err != nil {
			return nil, err
		}
		c.Month = c.Month.UTC()
		if last.Valid {
			c.LastAttempt = last.Time.UTC()
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RecordNoticeAttempt counts one try to mail the owner. sent marks the owner told; giveUp stops further tries.
func (s *Store) RecordNoticeAttempt(ctx context.Context, ownerID string, month, at time.Time, sent, giveUp bool) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE egress_caps SET notice_attempts = notice_attempts + 1, last_notice_attempt = $3,
		notified_at = CASE WHEN $4 THEN $3 ELSE notified_at END, notice_given_up = notice_given_up OR $5
		WHERE owner_id = $1 AND month = $2`, ownerID, month.UTC(), at.UTC(), sent, giveUp); err != nil {
		return fmt.Errorf("record egress cap mail try: %w", err)
	}
	return nil
}

// PruneCaps drops the caps of months before the given one.
func (s *Store) PruneCaps(ctx context.Context, before time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM egress_caps WHERE month < $1`, before.UTC()); err != nil {
		return fmt.Errorf("prune egress caps: %w", err)
	}
	return nil
}

// monthTxSQL adds up each owner's bytes sent since the month began: the
// hourly rows, plus the minutes of the hours not rolled up yet (the same
// split as volumeSQL, so no minute is counted twice). The meter stamps every
// row with its owner and tier, so deleted apps and projects still count, a new
// project starts with what the owner already used, and traffic of a plan with no
// cap (a paid org of the same owner) does not use up the Free allowance. Rows
// with no owner or a tier outside $2 cannot be attributed and are left out.
const monthTxSQL = `
	SELECT owner_id, SUM(bytes) FROM (
		SELECT owner_id, SUM(avg_tx_bps * samples * 60) AS bytes FROM app_net_hourly
		WHERE hour >= $1 AND owner_id <> '' AND tier = ANY($2) GROUP BY owner_id
		UNION ALL
		SELECT owner_id, SUM(tx_bps * 60) FROM app_net_samples
		WHERE ts >= $1 AND owner_id <> '' AND tier = ANY($2)
		  AND ts >= COALESCE((SELECT MAX(hour) + INTERVAL '1 hour' FROM app_net_hourly), '-infinity'::timestamptz)
		GROUP BY owner_id
	) parts GROUP BY owner_id`

// MonthTxBytesByOwner is each owner's bytes sent since the month began, on the given (lower-case) tiers.
func (s *Store) MonthTxBytesByOwner(ctx context.Context, month time.Time, tiers []string) (map[string]float64, error) {
	rows, err := s.db.QueryContext(ctx, monthTxSQL, month.UTC(), pq.Array(tiers))
	if err != nil {
		return nil, fmt.Errorf("month tx bytes: %w", err)
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var owner string
		var bytes float64
		if err := rows.Scan(&owner, &bytes); err != nil {
			return nil, err
		}
		out[owner] = bytes
	}
	return out, rows.Err()
}
