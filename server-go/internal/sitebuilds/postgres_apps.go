package sitebuilds

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// The two connection reads select the columns scanAppConnection reads, in its order.
const (
	appConnectionSQL = `SELECT app_id, project_id, provider, installation_id, repository_id, repository, branch, builder,
	root_dir, dockerfile_path, build_args, connected_by, COALESCE(inactive_reason, ''), created_at, updated_at, preview_settings
	FROM app_git_connections WHERE project_id = $1 AND app_id = $2`
	appConnectionsForPushSQL = `SELECT app_id, project_id, provider, installation_id, repository_id, repository, branch, builder,
	root_dir, dockerfile_path, build_args, connected_by, COALESCE(inactive_reason, ''), created_at, updated_at, preview_settings
	FROM app_git_connections WHERE provider = $1 AND installation_id = $2 AND repository_id = $3 AND branch = $4`
	appConnectionsForRepositorySQL = `SELECT app_id, project_id, provider, installation_id, repository_id, repository, branch, builder,
	root_dir, dockerfile_path, build_args, connected_by, COALESCE(inactive_reason, ''), created_at, updated_at, preview_settings
	FROM app_git_connections WHERE provider = $1 AND installation_id = $2 AND repository_id = $3`
	appConnectionsForInstallationSQL = `SELECT app_id, project_id, provider, installation_id, repository_id, repository, branch, builder,
	root_dir, dockerfile_path, build_args, connected_by, COALESCE(inactive_reason, ''), created_at, updated_at, preview_settings
	FROM app_git_connections WHERE provider = $1 AND installation_id = $2
	AND (cardinality($3::bigint[]) = 0 OR repository_id = ANY($3::bigint[]))`
)

// cancelAppBuildsSQL stops apps' queued and running builds, named by matching project and app id arrays.
const cancelAppBuildsSQL = `UPDATE site_builds SET status = 'CANCELLED', failure_reason = $3, finished_at = NOW(),
	lease_holder = NULL, lease_until = NULL WHERE kind = 'app' AND status IN ('QUEUED', 'RUNNING')
	AND (project_id, app_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`

func scanAppConnection(row scanner) (*AppConnection, error) {
	var connection AppConnection
	var args, previews []byte
	settings := &connection.Settings
	err := row.Scan(&connection.AppID, &connection.ProjectID, &connection.Provider, &connection.InstallationID, &connection.RepositoryID,
		&connection.Repository, &settings.Branch, &settings.Builder, &settings.RootDir, &settings.DockerfilePath, &args,
		&connection.ConnectedBy, &connection.InactiveReason, &connection.CreatedAt, &connection.UpdatedAt, &previews)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(previews, &connection.Previews); err != nil {
		return nil, fmt.Errorf("decode preview settings: %w", err)
	}
	connection.Previews = connection.Previews.normalised()
	if err := json.Unmarshal(args, &settings.BuildArgs); err != nil {
		return nil, fmt.Errorf("decode build arguments: %w", err)
	}
	return &connection, nil
}

func (s *PostgresStore) GetAppConnection(ctx context.Context, projectID, appID string) (*AppConnection, error) {
	row := s.db.QueryRowContext(ctx, appConnectionSQL, projectID, appID)
	connection, err := scanAppConnection(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return connection, err
}

func (s *PostgresStore) SaveAppConnection(ctx context.Context, connection *AppConnection) error {
	args, err := json.Marshal(connection.Settings.BuildArgs)
	if err != nil {
		return fmt.Errorf("encode build arguments: %w", err)
	}
	settings := connection.Settings
	result, err := s.db.ExecContext(ctx, `INSERT INTO app_git_connections
		(project_id, app_id, provider, installation_id, repository_id, repository, branch, builder, root_dir, dockerfile_path,
		 build_args, connected_by, created_at, updated_at, container_id)
		SELECT project_id, id, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NOW(), NOW(), container_id FROM apps WHERE project_id = $1 AND id = $2
		ON CONFLICT (project_id, app_id) DO UPDATE SET provider = EXCLUDED.provider, installation_id = EXCLUDED.installation_id,
		  repository_id = EXCLUDED.repository_id, repository = EXCLUDED.repository, branch = EXCLUDED.branch,
		  builder = EXCLUDED.builder, root_dir = EXCLUDED.root_dir, dockerfile_path = EXCLUDED.dockerfile_path,
		  build_args = EXCLUDED.build_args, connected_by = EXCLUDED.connected_by, inactive_reason = NULL, updated_at = NOW()`,
		connection.ProjectID, connection.AppID, connection.Provider, connection.InstallationID, connection.RepositoryID,
		connection.Repository, settings.Branch, settings.Builder, settings.RootDir, settings.DockerfilePath, args, connection.ConnectedBy)
	if err != nil {
		return fmt.Errorf("save the app's repository: %w", err)
	}
	return requireTouched(result, apphost.ErrAppNotFound)
}

func (s *PostgresStore) SaveAppPreviewMode(ctx context.Context, projectID, appID, mode string) error {
	return s.mergeAppPreviewSettings(ctx, projectID, appID, map[string]string{"mode": mode})
}

func (s *PostgresStore) SaveAppPreviewAccess(ctx context.Context, projectID, appID string, access PreviewAccess) error {
	return s.mergeAppPreviewSettings(ctx, projectID, appID, access)
}

func (s *PostgresStore) SaveAppPreviewVariables(ctx context.Context, projectID, appID string, variables []apphost.PreviewVariable) error {
	if variables == nil {
		variables = []apphost.PreviewVariable{}
	}
	return s.mergeAppPreviewSettings(ctx, projectID, appID, map[string]any{"variables": variables})
}

func (s *PostgresStore) SaveAppPreviewDatabase(ctx context.Context, projectID, appID string, read bool) error {
	return s.mergeAppPreviewSettings(ctx, projectID, appID, map[string]any{"databaseRead": read})
}

// mergeAppPreviewSettings writes the given keys in one statement, leaving the others as they are.
func (s *PostgresStore) mergeAppPreviewSettings(ctx context.Context, projectID, appID string, keys any) error {
	encoded, err := json.Marshal(keys)
	if err != nil {
		return fmt.Errorf("encode preview settings: %w", err)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE app_git_connections SET preview_settings = preview_settings || $3::jsonb, updated_at = NOW()
		WHERE app_id = $1 AND project_id = $2`, appID, projectID, encoded)
	if err != nil {
		return fmt.Errorf("save preview settings: %w", err)
	}
	return requireTouched(result, ErrNotConnected)
}

func (s *PostgresStore) DeleteAppConnection(ctx context.Context, projectID, appID string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM app_git_connections WHERE project_id = $1 AND app_id = $2`, projectID, appID)
	if err != nil {
		return fmt.Errorf("disconnect the app's repository: %w", err)
	}
	return requireTouched(result, ErrNotConnected)
}

func (s *PostgresStore) AppConnectionsForPush(ctx context.Context, provider string, installationID, repositoryID int64, branch string) ([]*AppConnection, error) {
	rows, err := s.db.QueryContext(ctx, appConnectionsForPushSQL, provider, installationID, repositoryID, branch)
	if err != nil {
		return nil, fmt.Errorf("find the apps a push builds: %w", err)
	}
	defer rows.Close()
	var found []*AppConnection
	for rows.Next() {
		connection, err := scanAppConnection(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, connection)
	}
	return found, rows.Err()
}

// AppConnectionsForRepository answers every app connected to the repository, whatever its branch (EXC-660).
func (s *PostgresStore) AppConnectionsForRepository(ctx context.Context, provider string, installationID, repositoryID int64) ([]*AppConnection, error) {
	rows, err := s.db.QueryContext(ctx, appConnectionsForRepositorySQL, provider, installationID, repositoryID)
	if err != nil {
		return nil, fmt.Errorf("find the apps connected to a repository: %w", err)
	}
	defer rows.Close()
	var found []*AppConnection
	for rows.Next() {
		connection, err := scanAppConnection(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, connection)
	}
	return found, rows.Err()
}

// AppConnectionsForInstallation answers the apps connected through an installation, or only to the given repositories.
func (s *PostgresStore) AppConnectionsForInstallation(ctx context.Context, provider string, installationID int64, repositoryIDs []int64) ([]*AppConnection, error) {
	if repositoryIDs == nil {
		repositoryIDs = []int64{}
	}
	rows, err := s.db.QueryContext(ctx, appConnectionsForInstallationSQL, provider, installationID, pq.Array(repositoryIDs))
	if err != nil {
		return nil, fmt.Errorf("find the apps connected through an installation: %w", err)
	}
	defer rows.Close()
	var found []*AppConnection
	for rows.Next() {
		connection, err := scanAppConnection(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, connection)
	}
	return found, rows.Err()
}

// forgetAppConnections drops the apps' connections through an installation (or to the given repositories) and cancels their builds.
func forgetAppConnections(ctx context.Context, tx *sql.Tx, provider string, installationID int64, repositoryIDs []int64) (int, error) {
	rows, err := tx.QueryContext(ctx, `DELETE FROM app_git_connections WHERE provider = $1 AND installation_id = $2
		AND (cardinality($3::bigint[]) = 0 OR repository_id = ANY($3::bigint[])) RETURNING project_id, app_id`,
		provider, installationID, pq.Array(repositoryIDs))
	if err != nil {
		return 0, fmt.Errorf("forget an installation's app connections: %w", err)
	}
	var projects, apps []string
	for rows.Next() {
		var projectID, appID string
		if err := rows.Scan(&projectID, &appID); err != nil {
			_ = rows.Close()
			return 0, err
		}
		projects, apps = append(projects, projectID), append(apps, appID)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, fmt.Errorf("forget an installation's app connections: %w", err)
	}
	if _, err := tx.ExecContext(ctx, cancelAppBuildsSQL, pq.Array(projects), pq.Array(apps), appLostReason); err != nil {
		return 0, fmt.Errorf("cancel the forgotten apps' builds: %w", err)
	}
	return len(apps), nil
}

// appBuildRateLock serialises one project's app build count, so two pushes cannot both take its last slot.
const appBuildRateLock = 354_000_002

// appBuildWindow is the span the plan's app builds per hour counts over.
const appBuildWindow = time.Hour

// takeAppBuildSlot counts a queued app build against its project's last hour inside the enqueue's
// transaction, so a rolled-back enqueue gives the slot back.
func takeAppBuildSlot(ctx context.Context, tx *sql.Tx, build *Build) error {
	if build.Kind != KindApp || build.Status != StatusQueued {
		return nil
	}
	if build.App == nil || build.App.MaxBuildsPerHour <= 0 {
		return overCap(build, appBuildWait(appBuildWindow))
	}
	wait, err := appBuildWaitIn(ctx, tx, build.ProjectID, build.CreatedAt, build.App.MaxBuildsPerHour)
	if err != nil {
		return err
	}
	return overCap(build, appBuildWait(wait))
}

func appBuildWaitIn(ctx context.Context, tx *sql.Tx, projectID string, now time.Time, perHour int) (time.Duration, error) {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, appBuildRateLock, projectID); err != nil {
		return 0, fmt.Errorf("lock the project's app build rate: %w", err)
	}
	since := now.Add(-appBuildWindow)
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_build_attempts WHERE project_id = $1 AND attempted_at <= $2`, projectID, since); err != nil {
		return 0, fmt.Errorf("forget old app builds: %w", err)
	}
	var counted int
	var oldest sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*), MIN(attempted_at) FROM (SELECT attempted_at FROM app_build_attempts
		WHERE project_id = $1 ORDER BY attempted_at DESC LIMIT $2) AS recent`, projectID, perHour).Scan(&counted, &oldest)
	if err != nil {
		return 0, fmt.Errorf("count the project's app builds: %w", err)
	}
	if counted >= perHour && oldest.Valid {
		return oldest.Time.Add(appBuildWindow).Sub(now), nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO app_build_attempts (project_id, attempted_at, container_id) VALUES ($1, $2, COALESCE((SELECT container_id FROM database_instances WHERE project_id = $1), (SELECT container_id FROM apps WHERE project_id = $1 LIMIT 1)))`, projectID, now); err != nil {
		return 0, fmt.Errorf("record the app build: %w", err)
	}
	return 0, nil
}

func (s *PostgresStore) CancelQueued(ctx context.Context, kind, reason string) (int, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE site_builds SET status = 'CANCELLED', failure_reason = $2, finished_at = NOW()
		WHERE kind = $1 AND status = 'QUEUED'`, kind, reason)
	if err != nil {
		return 0, fmt.Errorf("cancel the queued %s builds: %w", kind, err)
	}
	cancelled, err := result.RowsAffected()
	return int(cancelled), err
}
