package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/creditmeter"
)

// openSurgeSQL writes a window under the org the app's project belongs to. The join and the org column are those of
// planbudget.OrgAppsFrom and planbudget.AppOrgID, spelled out so the query is one literal; a test holds them equal.
const openSurgeSQL = `INSERT INTO app_surge_windows (deploy_id, project_id, app_id, org_id, started_at, until_at, cpu_milli, memory_bytes)
	SELECT $1, a.project_id, a.id, COALESCE(pc.org_id, d.org_id), $4, $5, $6, $7
	FROM apps a
	LEFT JOIN projects pc ON pc.id = COALESCE(a.container_id, a.project_id)
	LEFT JOIN database_instances d ON d.project_id = a.project_id
	WHERE a.project_id = $2 AND a.id = $3 AND COALESCE(pc.org_id, d.org_id) IS NOT NULL`

// maxSurgeLength is the longest a window may run: the hard cap on a standby is a day. The table checks it, and the meter's
// query uses it to read only the windows that started within a day before the hour, through the (org_id, started_at) index.
const maxSurgeLength = 24 * time.Hour

// errNoSurgeOrg is a window of an app whose org cannot be found: nobody could be billed for it.
var errNoSurgeOrg = errors.New("the app has no org to bill the warm copies to")

// OpenSurge records the window of the warm copies of a blue-green switch (EXC-918). The app has one warm set at a time,
// so any window of the app still open ends where this one starts, in the same transaction. Recording a window that is
// already there changes nothing, so a retry, a restart or a second replica never makes a second one or a longer one.
func (s *Store) OpenSurge(ctx context.Context, window apphost.SurgeWindow) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin the surge window: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`, window.ProjectID, window.AppID); err != nil {
		return fmt.Errorf("lock the app's surge windows: %w", err)
	}
	var recorded bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_surge_windows WHERE deploy_id = $1)`, window.DeployID).Scan(&recorded); err != nil {
		return fmt.Errorf("look for the surge window: %w", err)
	}
	if recorded {
		return tx.Commit()
	}

	if _, err := tx.ExecContext(ctx, `UPDATE app_surge_windows SET ended_at = LEAST($3, until_at)
		WHERE project_id = $1 AND app_id = $2 AND ended_at IS NULL`, window.ProjectID, window.AppID, window.From.UTC()); err != nil {
		return fmt.Errorf("end the earlier surge window: %w", err)
	}
	result, err := tx.ExecContext(ctx, openSurgeSQL,
		window.DeployID, window.ProjectID, window.AppID, window.From.UTC(), window.Until.UTC(), window.CPUMilli, window.MemoryBytes)
	if err != nil {
		return fmt.Errorf("record the surge window: %w", err)
	}
	if rows, err := result.RowsAffected(); err != nil || rows != 1 {
		return errNoSurgeOrg
	}
	return tx.Commit()
}

// CloseAppSurge ends the app's open window at `at`, or at the window's own end if that came first. A window already
// ended keeps its end, so closing twice, or after the standby ran out, changes nothing.
func (s *Store) CloseAppSurge(ctx context.Context, projectID, appID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE app_surge_windows SET ended_at = LEAST($3, until_at)
		WHERE project_id = $1 AND app_id = $2 AND ended_at IS NULL`, projectID, appID, at.UTC())
	if err != nil {
		return fmt.Errorf("end the surge window: %w", err)
	}
	return nil
}

// SurgeWindows are the windows of the org that overlap [from, to), each ending when its copies stopped or were due to,
// whichever came first. An org on a plan the meter does not charge has none.
func (s *Store) SurgeWindows(ctx context.Context, orgID string, from, to time.Time) ([]creditmeter.SurgeWindow, error) {
	if _, charged, err := s.orgAllowance(ctx, s.db, orgID); err != nil || !charged {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT started_at, LEAST(until_at, COALESCE(ended_at, until_at)), cpu_milli, memory_bytes
		FROM app_surge_windows
		WHERE org_id = $1 AND started_at < $3 AND started_at > $4 AND LEAST(until_at, COALESCE(ended_at, until_at)) > $2
		ORDER BY started_at, deploy_id`, orgID, from.UTC(), to.UTC(), from.UTC().Add(-maxSurgeLength))
	if err != nil {
		return nil, fmt.Errorf("read the surge windows: %w", err)
	}
	defer rows.Close()
	var windows []creditmeter.SurgeWindow
	for rows.Next() {
		var window creditmeter.SurgeWindow
		if err := rows.Scan(&window.From, &window.To, &window.CPUMilli, &window.MemoryBytes); err != nil {
			return nil, err
		}
		window.From, window.To = window.From.UTC(), window.To.UTC()
		windows = append(windows, window)
	}
	return windows, rows.Err()
}

var _ creditmeter.SurgeSource = (*Store)(nil)
