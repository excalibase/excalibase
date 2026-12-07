package sitebuilds

import (
	"context"
	"fmt"
	"time"
)

// waitingPreviewDeploysSQL joins the finished app preview builds to their preview, which must still be building the build's own
// commit: a preview another build or a removal has moved on from is nobody's to wait for.
const waitingPreviewDeploysSQL = `SELECT b.id, b.kind, COALESCE(b.site_id, ''), COALESCE(b.app_id, ''), b.project_id, b.status, b.trigger, b.commit_sha,
	COALESCE(b.commit_message, ''), b.settings, COALESCE(b.delivery_id, ''), b.cpu_millis, b.memory, b.disk, b.timeout_seconds,
	b.project_concurrency, COALESCE(b.deploy_id, ''), COALESCE(b.failure_kind, ''), COALESCE(b.failure_reason, ''), b.requested_by,
	b.created_at, b.started_at, b.finished_at, COALESCE(b.preview_id, b.app_preview_id, ''), b.requeues,
	CASE WHEN b.status = 'QUEUED' THEN COALESCE(b.wait_reason, '') ELSE '' END
	FROM site_builds b JOIN app_previews p ON p.id = b.app_preview_id AND p.project_id = b.project_id
	WHERE b.kind = 'app' AND b.status = 'SUCCEEDED' AND COALESCE(b.deploy_id, '') <> '' AND b.finished_at < $1
	AND p.status = 'BUILDING' AND p.commit_sha = b.commit_sha
	ORDER BY b.finished_at LIMIT 200`

func (s *PostgresStore) PreviewDeploysWaiting(ctx context.Context, finishedBefore time.Time) ([]*Build, error) {
	rows, err := s.db.QueryContext(ctx, waitingPreviewDeploysSQL, finishedBefore)
	if err != nil {
		return nil, fmt.Errorf("list the preview deploys still waited on: %w", err)
	}
	defer rows.Close()
	builds := []*Build{}
	for rows.Next() {
		build, err := scanBuild(rows)
		if err != nil {
			return nil, err
		}
		builds = append(builds, build)
	}
	return builds, rows.Err()
}
