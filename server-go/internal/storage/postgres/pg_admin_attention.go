package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
)

var _ adminconsole.AttentionReader = (*AdminConsole)(nil)

// Both lists are read by keyset, never OFFSET: the page after a row is found
// by seeking past its (time, id), so a deep page costs what the first does and
// rows suspended while someone scrolls cannot shift a page.
const (
	suspendedPageSQL = `
		SELECT user_id, COALESCE(email, ''), COALESCE(reason, ''), suspended_at
		FROM abuse_suspensions
		WHERE suspended_at > $1
		  AND ($2::timestamptz IS NULL OR (suspended_at, user_id) < ($2::timestamptz, $3::text))
		ORDER BY suspended_at DESC, user_id DESC
		LIMIT $4`

	suspendedTotalSQL = `SELECT COUNT(*) FROM abuse_suspensions WHERE suspended_at > $1`

	failedFilter = `di.status = 'FAILED' OR di.current_stage = 'FAILED'`

	// Projects with no updated_at sort last, so after a row that has one they all
	// still come, and after one that has none only the smaller ids do.
	failedPageSQL = `
		WITH usage AS (
	SELECT DISTINCT ON (project_id) project_id, cpu_usage_cores, memory_usage_mb
	FROM database_metrics
	WHERE timestamp > NOW() - INTERVAL '15 minutes'
	ORDER BY project_id, timestamp DESC)
		SELECT di.project_id, COALESCE(di.project_name, ''), di.org_id, COALESCE(u.email, ''), CASE WHEN s.user_id IS NOT NULL THEN 'suspended' WHEN NOT u.active THEN 'disabled' ELSE 'active' END,
	       di.status, COALESCE(di.failure_reason, ''), COALESCE(usage.cpu_usage_cores, 0), COALESCE(usage.memory_usage_mb, 0), di.updated_at
	FROM database_instances di
	JOIN orgs o ON o.id = di.org_id
	JOIN users u ON u.id = o.owner_id
	LEFT JOIN abuse_suspensions s ON s.user_id = u.id
	LEFT JOIN usage ON usage.project_id = di.project_id 
		WHERE (di.status = 'FAILED' OR di.current_stage = 'FAILED')
		  AND (NOT $1::bool
		       OR ($2::timestamptz IS NOT NULL AND (di.updated_at IS NULL OR (di.updated_at, di.project_id) < ($2::timestamptz, $3::text)))
		       OR ($2::timestamptz IS NULL AND di.updated_at IS NULL AND di.project_id < $3::text))
		ORDER BY di.updated_at DESC NULLS LAST, di.project_id DESC
		LIMIT $4`

	failedTotalSQL = `SELECT COUNT(*) FROM database_instances di WHERE di.status = 'FAILED' OR di.current_stage = 'FAILED'`
)

const (
	// A marked container is judged as the sweep judges it: an app or site holds it by container_id,
	// or by the project id the container was made for. A container nothing holds is not stuck: the
	// sweep removes it on its next pass.
	stuckHeldBy = `(t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id))`
	stuckFilter = `p.status = 'DELETED' AND (EXISTS (SELECT 1 FROM apps t WHERE ` + stuckHeldBy + `) OR EXISTS (SELECT 1 FROM sites t WHERE ` + stuckHeldBy + `))`

	stuckPageSQL = `
		SELECT id, name, org_id, org_name, apps, sites, marked_at FROM (
			SELECT p.id, p.name, p.org_id, COALESCE(o.name, '') AS org_name,
			       (SELECT COUNT(*) FROM apps t WHERE (t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id))) AS apps,
			       (SELECT COUNT(*) FROM sites t WHERE (t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id))) AS sites,
			       COALESCE(p.deleted_at, p.updated_at) AS marked_at
			FROM projects p LEFT JOIN orgs o ON o.id = p.org_id
			WHERE p.status = 'DELETED' AND (EXISTS (SELECT 1 FROM apps t WHERE (t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id))) OR EXISTS (SELECT 1 FROM sites t WHERE (t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id))))) marked
		WHERE (NOT $1::bool OR (marked_at, id) < ($2::timestamptz, $3::text))
		ORDER BY marked_at DESC, id DESC
		LIMIT $4`

	stuckTotalSQL = `SELECT COUNT(*) FROM projects p WHERE p.status = 'DELETED' AND (EXISTS (SELECT 1 FROM apps t WHERE (t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id))) OR EXISTS (SELECT 1 FROM sites t WHERE (t.container_id = p.id OR (p.legacy_id IS NOT NULL AND t.project_id = p.legacy_id))))`
)

// cursorArgs are a cursor's time and id as query arguments; a nil time is SQL NULL.
func cursorArgs(after *adminconsole.Cursor) (any, string) {
	if after == nil || after.At == nil {
		if after == nil {
			return nil, ""
		}
		return nil, after.ID
	}
	return *after.At, after.ID
}

// ListSuspended pages the accounts suspended since query.Since, newest first.
func (a *AdminConsole) ListSuspended(ctx context.Context, query adminconsole.AttentionQuery) (adminconsole.CursorPage[adminconsole.SuspendedBrief], error) {
	page := adminconsole.CursorPage[adminconsole.SuspendedBrief]{Items: []adminconsole.SuspendedBrief{}}
	if err := a.db.QueryRowContext(ctx, suspendedTotalSQL, query.Since).Scan(&page.Total); err != nil {
		return page, fmt.Errorf("count suspended: %w", err)
	}
	at, id := cursorArgs(query.After)
	rows, err := a.db.QueryContext(ctx, suspendedPageSQL, query.Since, at, id, query.Limit+1)
	if err != nil {
		return page, fmt.Errorf("suspended page: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var brief adminconsole.SuspendedBrief
		var suspendedAt sql.NullTime
		if err := rows.Scan(&brief.UserID, &brief.Email, &brief.Reason, &suspendedAt); err != nil {
			return page, err
		}
		brief.SuspendedAt = suspendedAt.Time
		page.Items = append(page.Items, brief)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > query.Limit {
		page.Items = page.Items[:query.Limit]
		last := page.Items[query.Limit-1]
		page.NextCursor = adminconsole.EncodeCursor(adminconsole.Cursor{At: &last.SuspendedAt, ID: last.UserID})
	}
	return page, nil
}

// ListFailedProjects pages the failed projects, most recently changed first.
func (a *AdminConsole) ListFailedProjects(ctx context.Context, query adminconsole.AttentionQuery) (adminconsole.CursorPage[adminconsole.ProjectBrief], error) {
	page := adminconsole.CursorPage[adminconsole.ProjectBrief]{Items: []adminconsole.ProjectBrief{}}
	if err := a.db.QueryRowContext(ctx, failedTotalSQL).Scan(&page.Total); err != nil {
		return page, fmt.Errorf("count failed projects: %w", err)
	}
	at, id := cursorArgs(query.After)
	rows, err := a.db.QueryContext(ctx, failedPageSQL, query.After != nil, at, id, query.Limit+1)
	if err != nil {
		return page, fmt.Errorf("failed projects page: %w", err)
	}
	defer rows.Close()
	var changed []sql.NullTime
	for rows.Next() {
		var brief adminconsole.ProjectBrief
		var updated sql.NullTime
		if err := rows.Scan(&brief.ProjectID, &brief.ProjectName, &brief.OrgID, &brief.OwnerEmail, &brief.OwnerStatus,
			&brief.Status, &brief.FailureReason, &brief.CPUCores, &brief.MemoryMB, &updated); err != nil {
			return page, err
		}
		page.Items = append(page.Items, brief)
		changed = append(changed, updated)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > query.Limit {
		page.Items = page.Items[:query.Limit]
		cursor := adminconsole.Cursor{ID: page.Items[query.Limit-1].ProjectID}
		if last := changed[query.Limit-1]; last.Valid {
			cursor.At = &last.Time
		}
		page.NextCursor = adminconsole.EncodeCursor(cursor)
	}
	return page, nil
}

// ListStuckContainers pages the marked containers that apps or sites still hold, newest mark first.
func (a *AdminConsole) ListStuckContainers(ctx context.Context, query adminconsole.AttentionQuery) (adminconsole.CursorPage[adminconsole.StuckContainerBrief], error) {
	page := adminconsole.CursorPage[adminconsole.StuckContainerBrief]{Items: []adminconsole.StuckContainerBrief{}}
	if err := a.db.QueryRowContext(ctx, stuckTotalSQL).Scan(&page.Total); err != nil {
		return page, fmt.Errorf("count stuck containers: %w", err)
	}
	at, id := cursorArgs(query.After)
	rows, err := a.db.QueryContext(ctx, stuckPageSQL, query.After != nil && at != nil, at, id, query.Limit+1)
	if err != nil {
		return page, fmt.Errorf("stuck containers page: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var brief adminconsole.StuckContainerBrief
		if err := rows.Scan(&brief.ContainerID, &brief.ContainerName, &brief.OrgID, &brief.OrgName, &brief.Apps, &brief.Sites, &brief.MarkedAt); err != nil {
			return page, err
		}
		page.Items = append(page.Items, brief)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > query.Limit {
		page.Items = page.Items[:query.Limit]
		last := page.Items[query.Limit-1]
		page.NextCursor = adminconsole.EncodeCursor(adminconsole.Cursor{At: &last.MarkedAt, ID: last.ContainerID})
	}
	return page, nil
}
