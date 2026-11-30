package postgres

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
)

const (
	storageLargestLimit = 10
	// sizeFreshness is how old a size sample may be and still count: the
	// sampler writes one a minute, so an older one means it stopped.
	sizeFreshness = time.Hour
	statusDone    = "COMPLETED"
	statusFailed  = "FAILED"
	statusRunning = "IN_PROGRESS"
)

// latestSizesSQL is each existing project's newest size sample inside the freshness window.
const latestSizesSQL = `
	SELECT latest.project_id, COALESCE(NULLIF(di.project_name, ''), latest.project_id), latest.database_size_bytes
	FROM (
		SELECT DISTINCT ON (project_id) project_id, database_size_bytes
		FROM database_metrics
		WHERE timestamp >= $1 AND database_size_bytes IS NOT NULL
		ORDER BY project_id, timestamp DESC
	) latest
	JOIN database_instances di ON di.project_id = latest.project_id`

const backupTotalsSQL = `
	SELECT COUNT(*), COUNT(*) FILTER (WHERE status = $2), COUNT(*) FILTER (WHERE status = $3),
	       COUNT(*) FILTER (WHERE status = $4), MAX(timestamp) FILTER (WHERE status = $2)
	FROM backup_records WHERE timestamp >= $1`

const backupsPerDaySQL = `
	SELECT to_char(timestamp AT TIME ZONE 'UTC', 'YYYY-MM-DD'), COUNT(*), COUNT(*) FILTER (WHERE status = $2)
	FROM backup_records WHERE timestamp >= $1 GROUP BY 1`

// StorageAnalytics reads the Storage tab: database sizes from the sampler,
// object storage from the quota counters and backups from backup records.
// Every query is bounded by the window or by one row per project.
func (a *AdminConsole) StorageAnalytics(ctx context.Context, days int) (*adminconsole.StorageAnalytics, error) {
	result := &adminconsole.StorageAnalytics{WindowDays: days, Largest: []adminconsole.ProjectSize{}}
	if err := a.databaseSizes(ctx, result); err != nil {
		return nil, err
	}
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(bytes_used), 0)::bigint FROM storage_quota`).Scan(&result.ObjectBytes); err != nil {
		return nil, fmt.Errorf("object storage: %w", err)
	}
	backups, err := a.backupAnalytics(ctx, days)
	if err != nil {
		return nil, err
	}
	result.Backups = *backups
	return result, nil
}

func (a *AdminConsole) databaseSizes(ctx context.Context, result *adminconsole.StorageAnalytics) error {
	rows, err := a.db.QueryContext(ctx, latestSizesSQL, time.Now().Add(-sizeFreshness))
	if err != nil {
		return fmt.Errorf("database sizes: %w", err)
	}
	defer rows.Close()
	var all []adminconsole.ProjectSize
	for rows.Next() {
		var size adminconsole.ProjectSize
		if err := rows.Scan(&size.ProjectID, &size.ProjectName, &size.Bytes); err != nil {
			return err
		}
		result.DatabaseBytes += size.Bytes
		all = append(all, size)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	result.ProjectsMeasured = len(all)
	result.Largest = largestSizes(all, storageLargestLimit)
	return nil
}

func largestSizes(all []adminconsole.ProjectSize, limit int) []adminconsole.ProjectSize {
	sorted := slices.Clone(all)
	slices.SortFunc(sorted, func(a, b adminconsole.ProjectSize) int { return cmp.Compare(b.Bytes, a.Bytes) })
	return sorted[:min(limit, len(sorted))]
}

func (a *AdminConsole) backupAnalytics(ctx context.Context, days int) (*adminconsole.BackupAnalytics, error) {
	start := windowStart(time.Now(), days)
	result := &adminconsole.BackupAnalytics{}
	var last sql.NullTime
	if err := a.db.QueryRowContext(ctx, backupTotalsSQL, start, statusDone, statusFailed, statusRunning).
		Scan(&result.Total, &result.Completed, &result.Failed, &result.InProgress, &last); err != nil {
		return nil, fmt.Errorf("backup totals: %w", err)
	}
	if last.Valid {
		result.LastCompletedAt = last.Time.UTC().Format(time.RFC3339)
	}
	perDay, err := a.dayCounts(ctx, backupsPerDaySQL, start, statusFailed)
	if err != nil {
		return nil, fmt.Errorf("backups per day: %w", err)
	}
	result.PerDay = fillDays(start, days, perDay)
	return result, nil
}
