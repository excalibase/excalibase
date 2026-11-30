package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/egresscap"
)

// RecordCap stores a project's passing of its monthly egress allowance and
// answers whether this is the first time this month. A repeat changes nothing:
// the mail and the throttle are decided once per project and month.
func (s *Store) RecordCap(ctx context.Context, c egresscap.Cap) (bool, error) {
	result, err := s.db.ExecContext(ctx, `INSERT INTO egress_caps (project_id, month, project_name, owner_id, org_id, tier, tx_bytes, cap_bytes, throttle_bps)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (project_id, month) DO NOTHING`,
		c.ProjectID, c.Month.UTC(), c.ProjectName, c.OwnerID, c.OrgID, c.Tier, c.TxBytes, c.CapBytes, c.ThrottleBps)
	if err != nil {
		return false, fmt.Errorf("record egress cap: %w", err)
	}
	rows, err := result.RowsAffected()
	return rows > 0, err
}

// ProjectOverEgressCap says whether the project was capped in the calendar month starting at month.
func (s *Store) ProjectOverEgressCap(ctx context.Context, projectID string, month time.Time) (bool, error) {
	var capped bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM egress_caps WHERE project_id = $1 AND month = $2)`,
		projectID, month.UTC()).Scan(&capped)
	if err != nil {
		return false, fmt.Errorf("read egress cap: %w", err)
	}
	return capped, nil
}

// UnnotifiedCaps lists the caps of a month whose owner has not been mailed.
func (s *Store) UnnotifiedCaps(ctx context.Context, month time.Time) ([]egresscap.Cap, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT project_id, project_name, owner_id, org_id, tier, month, tx_bytes, cap_bytes, throttle_bps
		FROM egress_caps WHERE month = $1 AND notified_at IS NULL ORDER BY capped_at, project_id`, month.UTC())
	if err != nil {
		return nil, fmt.Errorf("unnotified egress caps: %w", err)
	}
	defer rows.Close()
	var out []egresscap.Cap
	for rows.Next() {
		var c egresscap.Cap
		if err := rows.Scan(&c.ProjectID, &c.ProjectName, &c.OwnerID, &c.OrgID, &c.Tier, &c.Month, &c.TxBytes, &c.CapBytes, &c.ThrottleBps); err != nil {
			return nil, err
		}
		c.Month = c.Month.UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// MarkNotified records that the owner was mailed.
func (s *Store) MarkNotified(ctx context.Context, projectID string, month, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE egress_caps SET notified_at = $3 WHERE project_id = $1 AND month = $2`,
		projectID, month.UTC(), at.UTC()); err != nil {
		return fmt.Errorf("mark egress cap notified: %w", err)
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

// monthTxSQL adds up each project's bytes sent since the month began: the
// hourly rows, plus the minutes of the hours not rolled up yet (the same
// split as volumeSQL, so no minute is counted twice). Deleted apps count:
// the allowance belongs to the project, not to an app.
const monthTxSQL = `
	SELECT project_id, SUM(bytes) FROM (
		SELECT project_id, SUM(avg_tx_bps * samples * 60) AS bytes FROM app_net_hourly WHERE hour >= $1 GROUP BY project_id
		UNION ALL
		SELECT project_id, SUM(tx_bps * 60) FROM app_net_samples
		WHERE ts >= $1 AND ts >= COALESCE((SELECT MAX(hour) + INTERVAL '1 hour' FROM app_net_hourly), '-infinity'::timestamptz)
		GROUP BY project_id
	) parts GROUP BY project_id`

// MonthTxBytes is each project's bytes sent since the month began.
func (s *Store) MonthTxBytes(ctx context.Context, month time.Time) (map[string]float64, error) {
	rows, err := s.db.QueryContext(ctx, monthTxSQL, month.UTC())
	if err != nil {
		return nil, fmt.Errorf("month tx bytes: %w", err)
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var project string
		var bytes float64
		if err := rows.Scan(&project, &bytes); err != nil {
			return nil, err
		}
		out[project] = bytes
	}
	return out, rows.Err()
}
