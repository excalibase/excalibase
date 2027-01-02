package postgres

import (
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// The flagged queries are spelled out as single literals so the analyzer sees
// constant text; these cases pin each one to the shared column list it must
// match, so a column added to one list cannot drift from its scan order.
func TestQueryTextMatchesSharedColumns(t *testing.T) {
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"findUserByIDSQL", findUserByIDSQL, `SELECT ` + userColumns + ` FROM users WHERE id = $1`},
		{"findUserByUsernameSQL", findUserByUsernameSQL, `SELECT ` + userColumns + ` FROM users WHERE lower(username) = lower($1)`},
		{"findUserByEmailSQL", findUserByEmailSQL, `SELECT ` + userColumns + ` FROM users WHERE lower(email) = lower($1)
		 ORDER BY kind = 'human' DESC LIMIT 1`},
		{"findAllUsersSQL", findAllUsersSQL, `SELECT ` + userColumns + ` FROM users`},
		{"findUserByIdentitySQL", findUserByIdentitySQL, `SELECT ` + prefixedUserColumns + ` FROM users u JOIN studio_identities i ON i.user_id = u.id
		 WHERE i.provider = $1 AND i.subject = $2`},
		{"findTokenByHashSQL", findTokenByHashSQL, `SELECT ` + tokenColumns + ` FROM access_tokens WHERE token_hash = $1`},
		{"listTokensByUserSQL", listTokensByUserSQL, `SELECT ` + tokenColumns + ` FROM access_tokens WHERE user_id = $1 AND status = 'active'`},
		{"findTokenByKeyIDSQL", findTokenByKeyIDSQL, `SELECT ` + tokenColumns + ` FROM access_tokens WHERE key_id = $1`},
		{"lockTokenByKeyIDSQL", lockTokenByKeyIDSQL, `SELECT ` + tokenColumns + ` FROM access_tokens WHERE key_id = $1 FOR UPDATE`},
		{"listTokensByProjectSQL", listTokensByProjectSQL, `SELECT ` + tokenColumns + ` FROM access_tokens WHERE project_id = $1 ORDER BY created_at, token_hash`},
		{"findRestoreJobSQL", findRestoreJobSQL, restoreJobColumns + `
		WHERE id = $1 AND ($2 IN (source_project_id, new_project_id))`},
		{"insertLogDrainSQL", insertLogDrainSQL, `INSERT INTO log_drains (` + logDrainColumns + `, container_id, root_maker)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,0,0,$13,NULL,0,0,$14,$15,$16,
		(SELECT container_id FROM database_instances WHERE project_id = $2), $17)`},
		{"findPendingInviteSQL", findPendingInviteSQL, `SELECT ` + pendingInviteColumns + ` FROM pending_invites WHERE token_hash = $1 AND expires_at > $2`},
		{"acceptPendingInviteSQL", acceptPendingInviteSQL, `DELETE FROM pending_invites WHERE token_hash = $1 AND expires_at > $2 RETURNING ` + pendingInviteColumns},
		{"listPendingInvitesSQL", listPendingInvitesSQL, `SELECT ` + pendingInviteColumns + ` FROM pending_invites WHERE org_id = $1`},
		{"findInstanceByProjectIDSQL", findInstanceByProjectIDSQL, `SELECT` + pgInstanceColumns + `
	FROM database_instances WHERE project_id = $1`},
		{"findAllInstancesSQL", findAllInstancesSQL, `SELECT` + pgInstanceColumns + `
	FROM database_instances`},
		{"findMarkedPromotionsSQL", findMarkedPromotionsSQL, `SELECT` + pgInstanceColumns + `
	FROM database_instances WHERE current_stage = 'PROMOTING'`},
		{"findInstancesByOwnerSQL", findInstancesByOwnerSQL, `SELECT` + pgInstanceColumns + `
	FROM database_instances WHERE owner_id = $1`},
		{"armDueWorkSQL", armDueWorkSQL, `
		INSERT INTO due_work (kind, project_id, due_at, updated_at)
		VALUES ($1, $2, GREATEST($3::timestamptz, $4::timestamptz), $4)
		ON CONFLICT (kind, project_id) DO UPDATE SET
			due_at = CASE WHEN ` + heldSQL + ` THEN due_work.due_at ELSE EXCLUDED.due_at END,
			rearm_due = CASE WHEN ` + heldSQL + ` THEN EXCLUDED.due_at ELSE NULL END,
			wake_due = CASE WHEN ` + heldSQL + ` THEN due_work.wake_due ELSE NULL END,
			lease_owner = CASE WHEN ` + heldSQL + ` THEN due_work.lease_owner ELSE NULL END,
			lease_expires_at = CASE WHEN ` + heldSQL + ` THEN due_work.lease_expires_at ELSE NULL END,
			attempts = CASE WHEN ` + heldSQL + ` THEN due_work.attempts ELSE 0 END,
			last_error = CASE WHEN ` + heldSQL + ` THEN due_work.last_error ELSE '' END,
			updated_at = $4`},
		{"auditPageSQL", auditPageSQL, auditSelect + `
	  AND ($1::bigint = 0 OR a.id < $1)
	  AND ($2::text[] IS NULL OR a.user_id = ANY($2))
	  AND ($3::text = '' OR a.action LIKE $3 || '%')
	  AND ($4::text = '' OR a.resource_id = $4 OR a.project_id = $4)
	ORDER BY a.id DESC
	LIMIT $5`},
		{"claimMajorUpgradeSQL", claimMajorUpgradeSQL, `UPDATE database_major_upgrades SET owner = $2, heartbeat_at = now()
		WHERE id = $1 AND status = 'RUNNING' AND heartbeat_at < now() - make_interval(secs => $3)
		RETURNING ` + majorUpgradeColumns},
		{"creditEntriesPageSQL", creditEntriesPageSQL, creditEntryColumns + ` FROM credit_entries WHERE org_id = $1 AND ($2 = 0 OR id < $2) ORDER BY id DESC LIMIT $3`},
		{"creditStatementEntrySQL", creditStatementEntrySQL, creditEntryColumns + ` FROM credit_entries WHERE org_id = $1 AND COALESCE(period_start, created_at) >= $2 AND COALESCE(period_start, created_at) < $3 ORDER BY COALESCE(period_start, created_at), id LIMIT $4`},
		{"creditTrialEligibleSQL", creditTrialEligibleSQL, `SELECT EXISTS (SELECT 1 FROM users u WHERE u.id = $1 AND ` + creditTrialEligible + `)`},
		{"deletionStandsOfSQL", deletionStandsOfSQL, `SELECT ` + deletionStandsSQL + ` FROM database_instances WHERE project_id = $1 AND status = $2`},
		{"directoryAppsSQL", directoryAppsSQL, `SELECT a.project_id, a.id, a.name, a.status, a.updated_at, COALESCE(d.project_name, pc.name, ''), o.id, o.owner_id, o.tier
	FROM ` + planbudget.OrgAppsFrom + ` JOIN orgs o ON o.id = ` + planbudget.AppOrgID + ` ORDER BY a.project_id, a.id`},
		{"endTakenBackSQL", endTakenBackSQL, `WITH ended AS (DELETE FROM due_work WHERE kind = 'project' AND NOT on_hold AND COALESCE(lease_expires_at < clock_timestamp(), TRUE)
			AND ` + takenBack + ` RETURNING project_id, route, done, undoing)
		INSERT INTO audit_log (action, resource, resource_id, project_id, details, timestamp)
		SELECT $1, 'project', project_id, project_id, jsonb_build_object('route', route, 'done', done, 'undoing', undoing)::text, clock_timestamp() FROM ended`},
		{"failedPageSQL", failedPageSQL, `
		WITH usage AS (` + latestMetricsSQL + `)
		SELECT ` + projectBriefColumns + `, di.updated_at` + projectBriefFrom + `
		WHERE (` + failedFilter + `)
		  AND (NOT $1::bool
		       OR ($2::timestamptz IS NOT NULL AND (di.updated_at IS NULL OR (di.updated_at, di.project_id) < ($2::timestamptz, $3::text)))
		       OR ($2::timestamptz IS NULL AND di.updated_at IS NULL AND di.project_id < $3::text))
		ORDER BY di.updated_at DESC NULLS LAST, di.project_id DESC
		LIMIT $4`},
		{"failedTotalSQL", failedTotalSQL, `SELECT COUNT(*) FROM database_instances di WHERE ` + failedFilter},
		{"findInstancesByOrgsSQL", findInstancesByOrgsSQL, findAllInstancesSQL + ` WHERE org_id = ANY($1) ORDER BY created_at, project_id`},
		{"findProjectSQL", findProjectSQL, `SELECT ` + projectColumns + ` FROM projects WHERE id = $1`},
		{"getProjectMemberSQL", getProjectMemberSQL, `SELECT m.project_id, m.org_id, m.user_id, m.role, m.created_at, u.email, u.username
		 FROM project_members m JOIN users u ON m.user_id = u.id
		 WHERE ` + memberOfProject + ` AND m.user_id = $2`},
		{"latestMajorUpgradeSQL", latestMajorUpgradeSQL, `SELECT ` + majorUpgradeColumns + ` FROM database_major_upgrades
		WHERE project_id = $1 ORDER BY started_at DESC, id DESC LIMIT 1`},
		{"latestRefusalsSQL", latestRefusalsSQL, refusalsSQL + `
		SELECT timestamp, user_id, project_id, action, details, email, suspended
		FROM refusals ORDER BY timestamp DESC LIMIT $4`},
		{"listProjectMembersSQL", listProjectMembersSQL, `SELECT m.project_id, m.org_id, m.user_id, m.role, m.created_at, u.email, u.username
		 FROM project_members m JOIN users u ON m.user_id = u.id
		 WHERE ` + memberOfProject},
		{"openRouteSQL", openRouteSQL, `SELECT EXISTS (SELECT 1 FROM due_work WHERE kind = 'project' AND project_id = $1 AND NOT ` + takenBack + `)`},
		{"ownedAppsSQL", ownedAppsSQL, `
		SELECT a.project_id, a.id, a.name, a.status, COALESCE((a.doc->>'replicas')::int, 0), COALESCE(d.project_name, pc.name, '')
		FROM ` + planbudget.OrgAppsFrom + `
		JOIN orgs o ON o.id = ` + planbudget.AppOrgID + `
		WHERE o.owner_id = $1 AND a.preview_of IS NULL
		ORDER BY a.project_id, a.created_at, a.id`},
		{"projectOwnersSQL", projectOwnersSQL, `SELECT x.project_id, o.owner_id, o.tier
	FROM (SELECT project_id, org_id FROM database_instances
	      UNION
	      SELECT a.project_id, ` + planbudget.AppOrgID + ` FROM ` + planbudget.OrgAppsFrom + `) x
	JOIN orgs o ON o.id = x.org_id`},
		{"projectsOfOrgSQL", projectsOfOrgSQL, `SELECT ` + projectColumns + ` FROM projects WHERE org_id = $1 ORDER BY created_at, id`},
		{"refusalTotalsSQL", refusalTotalsSQL, refusalsSQL + `
		SELECT COUNT(*) FILTER (WHERE action = $2),
		       COUNT(*) FILTER (WHERE action = $3),
		       COUNT(DISTINCT user_id),
		       COUNT(DISTINCT user_id) FILTER (WHERE active AND NOT suspended)
		FROM refusals`},
		{"signupDomainsSQL", signupDomainsSQL, customersSQL + `
		SELECT lower(split_part(email, '@', 2)) AS domain, COUNT(*), COUNT(*) FILTER (WHERE suspended)
		FROM customers GROUP BY domain ORDER BY COUNT(*) DESC, domain LIMIT $2`},
		{"signupTotalsSQL", signupTotalsSQL, customersSQL + `,
		refused AS (SELECT DISTINCT user_id FROM audit_log WHERE action IN ($3, $4) AND timestamp >= $1)
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE suspended),
		       COUNT(*) FILTER (WHERE NOT suspended AND last_login_at >= $2),
		       COUNT(*) FILTER (WHERE email_verified_at IS NOT NULL),
		       COUNT(*) FILTER (WHERE EXISTS (
		           SELECT 1 FROM orgs o JOIN database_instances di ON di.org_id = o.id WHERE o.owner_id = customers.id)),
		       COUNT(*) FILTER (WHERE NOT EXISTS (SELECT 1 FROM refused WHERE refused.user_id = customers.id))
		FROM customers`},
		{"stuckPageSQL", stuckPageSQL, `
		SELECT id, name, org_id, org_name, apps, sites, marked_at FROM (
			SELECT p.id, p.name, p.org_id, COALESCE(o.name, '') AS org_name,
			       (SELECT COUNT(*) FROM apps t WHERE ` + stuckHeldBy + `) AS apps,
			       (SELECT COUNT(*) FROM sites t WHERE ` + stuckHeldBy + `) AS sites,
			       COALESCE(p.deleted_at, p.updated_at) AS marked_at
			FROM projects p LEFT JOIN orgs o ON o.id = p.org_id
			WHERE ` + stuckFilter + `) marked
		WHERE (NOT $1::bool OR (marked_at, id) < ($2::timestamptz, $3::text))
		ORDER BY marked_at DESC, id DESC
		LIMIT $4`},
		{"stuckTotalSQL", stuckTotalSQL, `SELECT COUNT(*) FROM projects p WHERE ` + stuckFilter},
		{"userProfileSQL", userProfileSQL, `
	SELECT u.id, u.email, u.username, u.role, ` + statusExpr + `, u.email_verified_at, u.created_at, u.last_login_at, u.last_login_ip,
	       s.user_id IS NOT NULL, COALESCE(s.reason, ''), COALESCE(s.reason_code, ''), s.suspended_at,
	       (SELECT count(*) FROM abuse_suspension_apps g JOIN apps p ON p.id = g.app_id AND p.status <> 'ACTIVE'
	        AND NOT (p.status = 'PAUSED' AND COALESCE(p.doc->>'stoppedBy', '') = 'owner')
	        WHERE g.user_id = u.id AND g.start_after = 'infinity'),
	       ` + accountWorkOpenSQL + `
	FROM users u
	LEFT JOIN abuse_suspensions s ON s.user_id = u.id
	WHERE u.id = $1`},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s drifted from its column list:\n got: %q\nwant: %q", tc.name, tc.got, tc.want)
		}
	}
}

// WriteDeletionProtection keeps its query in the function, where the guard of every service writer reads it. So the
// file's own text is counted: the write and deletionStandsOfSQL both spell out the shared condition.
func TestDeletionProtectionSpellsOutWhenADeletionStands(t *testing.T) {
	source, err := os.ReadFile("pg_instances_deletion.go")
	if err != nil {
		t.Fatal(err)
	}
	if found := strings.Count(string(source), deletionStandsSQL); found != 2 {
		t.Fatalf("deletionStandsSQL is spelled out %d times, want 2", found)
	}
}
