package accountdelete

import "testing"

// The hand over's statements are written out whole (EXC-1324); each is still the text it was when pieced together.
func TestHandOverSQLIsTheSameTextAsItsParts(t *testing.T) {
	const stuckWhere = ` FROM account_deletions d WHERE d.user_id = $1 AND d.status = 'pending' AND d.due_at < now() - make_interval(secs => $2) AND NOT (d.requested_by = 'self' AND NOT d.delete_now AND d.link_owed)`
	const oneOrg = ` AND o.id = $3`
	for name, texts := range map[string][2]string{
		"is stuck":      {isStuckSQL, `SELECT EXISTS (SELECT 1 FROM abuse_suspensions s WHERE s.user_id = d.user_id)` + stuckWhere},
		"lock stuck":    {lockStuckSQL, `SELECT 1` + stuckWhere + ` AND d.busy_token = $3 FOR UPDATE OF d`},
		"org databases": {restoreOrgKeptDatabasesSQL, restoreKeptDatabasesSQL + oneOrg},
		"org services":  {restoreOrgKeptServicesSQL, restoreKeptServicesSQL + oneOrg},
	} {
		if texts[0] != texts[1] {
			t.Errorf("%s:\n got %q\nwant %q", name, texts[0], texts[1])
		}
	}
}
