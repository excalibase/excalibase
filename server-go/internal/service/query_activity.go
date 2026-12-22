package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// "Why is it slow" (EXC-739): the project's running sessions, who waits on whom, and cancelling one. Statement
// text comes only from pg_stat_statements, through the session's query id, so it is the normalized form (see
// activityText); a session with no match shows no text. Postgres only: MySQL is not covered.

// ErrActivityPostgresOnly refuses the view for a MySQL project.
var ErrActivityPostgresOnly = errors.New("running queries are shown for PostgreSQL projects only")

// ErrBackendGone is a cancel that matched no session: it ended, or the pid belongs to another connection now.
var ErrBackendGone = errors.New("that query is no longer running")

// ErrCancelInput is a cancel request that names no session.
var ErrCancelInput = errors.New("name the session by its pid and backendStart as listed")

// ActivitySession is one running session of the project's own roles.
type ActivitySession struct {
	PID            int    `json:"pid"`
	BackendStart   string `json:"backendStart"`
	Role           string `json:"role"`
	State          string `json:"state"`
	WaitEventType  string `json:"waitEventType,omitempty"`
	WaitEvent      string `json:"waitEvent,omitempty"`
	DurationMs     int64  `json:"durationMs"`
	BlockedBy      []int  `json:"blockedBy,omitempty"`
	Statement      string `json:"statement,omitempty"`
	StatementShown bool   `json:"statementAvailable"`
	// Truncated is text cut at the display cap: it cannot be planned.
	Truncated bool `json:"statementTruncated,omitempty"`
	// LastStatement marks the text of a session that is not running one now: it is the statement it ran last.
	LastStatement bool `json:"lastStatement,omitempty"`
	// Note says why there is no statement text.
	Note string `json:"note,omitempty"`
}

const stateActive = "active"

// activityMaxSessions caps the sessions returned, longest first; Total is how many there are.
const activityMaxSessions = 200

// ActivityReport is the sessions, longest-running first, and who blocks whom among them.
type ActivityReport struct {
	Engine   string            `json:"engine"`
	Total    int               `json:"total"`
	Sessions []ActivitySession `json:"sessions"`
	Locks    []LockNode        `json:"locks"`
}

const noStatementText = "statement text not available"

// ActivityService reads the project's sessions and cancels one. It reaches the primary the way slow queries
// do, as the superuser through the engine's exec, which keeps answering when the database is at its connection
// limit (superuser_reserved_connections).
type ActivityService struct {
	stats *QueryStatsService
	flags features.Flags
	limit int
}

func NewActivityService(stats *QueryStatsService, flags features.Flags) *ActivityService {
	return &ActivityService{stats: stats, flags: flags, limit: activityMaxSessions}
}

func (s *ActivityService) postgres(ctx context.Context, projectID string) (*domain.DatabaseInstance, error) {
	inst, err := s.stats.project(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if inst.DBType == domain.MySQL {
		return nil, ErrActivityPostgresOnly
	}
	return inst, nil
}

// List answers the project's sessions and its lock tree.
func (s *ActivityService) List(ctx context.Context, projectID string) (*ActivityReport, error) {
	inst, err := s.postgres(ctx, projectID)
	if err != nil {
		return nil, err
	}
	answer, err := s.stats.runPostgres(ctx, inst, activityScript(statsTargetOf(inst), s.limit))
	if err != nil {
		return nil, err
	}
	total, sessions, err := readActivity(answer)
	if err != nil {
		return nil, fmt.Errorf("read activity of %s: %w", projectID, err)
	}
	return &ActivityReport{Engine: engineNamePostgres, Total: total, Sessions: sessions, Locks: lockTree(sessions)}, nil
}

// rawSession is a session as the SQL reports it.
type rawSession struct {
	PID           int      `json:"pid"`
	BackendStart  string   `json:"backendStart"`
	Role          string   `json:"role"`
	State         string   `json:"state"`
	WaitEventType *string  `json:"waitEventType"`
	WaitEvent     *string  `json:"waitEvent"`
	DurationMs    *float64 `json:"durationMs"`
	BlockedBy     []int    `json:"blockedBy"`
	Statement     *string  `json:"statement"`
}

func readActivity(answer string) (int, []ActivitySession, error) {
	var parsed struct {
		Total    int          `json:"total"`
		Sessions []rawSession `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(answer), &parsed); err != nil {
		return 0, nil, errors.New("unexpected answer")
	}
	raw := parsed.Sessions
	sessions := make([]ActivitySession, 0, len(raw))
	for _, row := range raw {
		session := ActivitySession{PID: row.PID, BackendStart: row.BackendStart, Role: row.Role, State: row.State, BlockedBy: row.BlockedBy}
		if row.WaitEventType != nil {
			session.WaitEventType = *row.WaitEventType
		}
		if row.WaitEvent != nil {
			session.WaitEvent = *row.WaitEvent
		}
		if row.DurationMs != nil {
			session.DurationMs = int64(*row.DurationMs)
		}
		if row.Statement != nil {
			session.Statement, session.StatementShown, session.Truncated = activityText(*row.Statement)
			session.LastStatement = session.StatementShown && row.State != stateActive
		}
		if !session.StatementShown {
			session.Note = noStatementText
		}
		sessions = append(sessions, session)
	}
	return parsed.Total, sessions, nil
}

var backendStartFormat = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z$`)

// Cancel asks one session to stop its current statement (pg_cancel_backend, never terminate). The session is
// named by pid and backendStart as listed, and the check and the cancel are one statement, so a pid the server has
// reused for another connection matches nothing.
func (s *ActivityService) Cancel(ctx context.Context, projectID string, pid int, backendStart string) error {
	if pid <= 0 || !backendStartFormat.MatchString(backendStart) {
		return ErrCancelInput
	}
	inst, err := s.postgres(ctx, projectID)
	if err != nil {
		return err
	}
	answer, err := s.stats.runPostgres(ctx, inst, cancelScript(statsTargetOf(inst), pid, backendStart))
	if err != nil {
		return err
	}
	if answer != "1" {
		return ErrBackendGone
	}
	return nil
}

func cancelScript(target statsTarget, pid int, backendStart string) string {
	return `SET statement_timeout = '10s';
SELECT count(*) FROM (
  SELECT pg_catalog.pg_cancel_backend(a.pid) AS cancelled
  FROM pg_catalog.pg_stat_activity a JOIN pg_catalog.pg_roles r ON r.rolname = a.usename
  WHERE a.pid = ` + strconv.Itoa(pid) + `
    AND a.backend_start = ` + sqlQuote(backendStart) + `::timestamptz
    AND a.datid = ` + target.databaseOID + `
    AND a.backend_type = 'client backend'
    AND a.state = 'active'
    AND ` + projectStatementRoleFilter + `
) matched WHERE matched.cancelled;
`
}

func activityScript(target statsTarget, limit int) string {
	return `SET statement_timeout = '10s';
CREATE FUNCTION pg_temp.excalibase_activity() RETURNS text
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $excalibase_activity$
DECLARE
  stats_schema text;
  statements text := '(SELECT NULL::text AS query, NULL::bigint AS queryid, NULL::oid AS dbid, NULL::oid AS userid WHERE false)';
  query_id text := 'NULL::bigint';
  result text;
BEGIN
  IF current_setting('server_version_num')::int >= 140000 THEN
    query_id := 'a.query_id';
    SELECT n.nspname INTO stats_schema
      FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
      WHERE e.extname = 'pg_stat_statements'
        AND 'pg_stat_statements' = ANY (string_to_array(replace(current_setting('shared_preload_libraries'), ' ', ''), ','));
    IF stats_schema IS NOT NULL THEN
      statements := format('%I.pg_stat_statements', stats_schema);
    END IF;
  END IF;
  EXECUTE format($q$WITH RECURSIVE base AS (
      SELECT a.pid, a.backend_start, a.usename::text AS role, a.state, a.wait_event_type, a.wait_event,
        %s AS query_id, a.datid, r.oid AS role_oid,
        CASE WHEN a.state = 'active' THEN 0 WHEN a.state LIKE 'idle in transaction%%' THEN 1 ELSE 2 END AS rank,
        extract(epoch FROM (clock_timestamp() - coalesce(CASE WHEN a.state = 'active' THEN a.query_start ELSE a.state_change END, a.query_start))) * 1000 AS duration_ms
      FROM pg_stat_activity a JOIN pg_roles r ON r.rolname = a.usename
      WHERE a.datid = ` + target.databaseOID + ` AND a.backend_type = 'client backend'
        AND a.pid <> pg_backend_pid() AND ` + projectStatementRoleFilter + `
        AND ` + notPlatformStatement("a.query") + `
    ), top AS (
      SELECT * FROM base ORDER BY rank, duration_ms DESC NULLS LAST, pid LIMIT ` + strconv.Itoa(limit) + `
    ), waits AS MATERIALIZED (
      SELECT pid, pg_blocking_pids(pid) AS blocked_by FROM base WHERE wait_event_type = 'Lock'
    ), listed(pid) AS (
      SELECT pid FROM top
      UNION
      SELECT u.pid FROM listed l JOIN waits w ON w.pid = l.pid CROSS JOIN LATERAL unnest(w.blocked_by) AS u(pid) JOIN base b ON b.pid = u.pid
    )
    SELECT jsonb_build_object('total', (SELECT count(*) FROM base), 'sessions', coalesce(jsonb_agg(jsonb_build_object(
      'pid', x.pid, 'backendStart', to_char(x.backend_start AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
      'role', x.role, 'state', x.state, 'waitEventType', x.wait_event_type, 'waitEvent', x.wait_event,
      'durationMs', x.duration_ms, 'blockedBy', x.blocked_by, 'statement', x.statement) ORDER BY x.rank, x.duration_ms DESC NULLS LAST, x.pid), '[]'::jsonb))::text
    FROM (
      SELECT base.*, coalesce(waits.blocked_by, '{}'::int[]) AS blocked_by, st.query AS statement
      FROM base JOIN listed ON listed.pid = base.pid LEFT JOIN waits ON waits.pid = base.pid
      LEFT JOIN LATERAL (SELECT s.query FROM %s s
        WHERE s.queryid = base.query_id AND s.dbid = base.datid AND s.userid = base.role_oid LIMIT 1) st ON true
    ) x$q$, query_id, statements) INTO result;
  RETURN result;
END
$excalibase_activity$;
SELECT pg_temp.excalibase_activity();
`
}
