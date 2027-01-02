package accountdelete

import "testing"

// Each query is one literal; these cases hold it equal to the text it shares with others.
func TestQueryTextMatchesSharedText(t *testing.T) {
	for _, tc := range []struct{ name, got, want string }{
		{"cancelClaimSQL", cancelClaimSQL, `SELECT d.user_id, d.queued_projects || ARRAY(SELECT i.project_id FROM database_instances i WHERE i.project_id = ANY(d.scheduled_projects) AND i.project_id <> ALL(d.queued_projects) AND ` + markedForDeletionSQL + ` ORDER BY i.project_id), EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id), COALESCE(d.busy_until > now(), false) FROM account_deletions d WHERE d.cancel_hash = $1 AND d.status = 'pending' AND (d.due_at > now() OR d.link_owed) FOR UPDATE OF d`},
		{"heldProjectsSQL", heldProjectsSQL, `SELECT ARRAY(SELECT i.project_id FROM database_instances i WHERE i.org_id = $2 AND ` + heldByDeletionSQL + ` ORDER BY i.project_id), ARRAY(SELECT COALESCE(NULLIF(i.project_name, ''), i.project_id) FROM database_instances i WHERE i.org_id = $2 AND ` + heldByDeletionSQL + ` ORDER BY i.project_id), d.restore_due, d.busy_since + make_interval(secs => 2 * $3) FROM account_deletions d WHERE d.user_id = $1`},
	} {
		if tc.got != tc.want {
			t.Errorf("%s drifted from the text it shares:\n got: %q\nwant: %q", tc.name, tc.got, tc.want)
		}
	}
}
