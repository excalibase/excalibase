//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const mirrorIDSQL = `SELECT id FROM iam_attachments WHERE org_id = $1 AND user_id = $2 AND source = 'mirror'`

// A role change between two known roles rewrites the mirror row in place. A delete and an insert would fire the
// commit-time key check of 000188, which takes the person's advisory lock after this transaction already holds the
// member row, the reverse of the store's order, and would deadlock with a store write that waits on that row.
func TestRoleChangeRewritesTheMirrorRowInPlace(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-inplace", domain.OrgRoleAdmin)
	var before int64
	if err := env.store.db.QueryRow(mirrorIDSQL, writeOrgID, person).Scan(&before); err != nil {
		t.Fatal(err)
	}
	mustExec(t, env.store, updateRoleSQL, domain.OrgRoleViewer, writeOrgID, person)
	var after int64
	if err := env.store.db.QueryRow(mirrorIDSQL, writeOrgID, person).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("the mirror row was replaced (id %d -> %d), not rewritten", before, after)
	}
	wantAttachments(t, env.store, writeOrgID, person, mirrorOf(viewerPolicy))
	mustExec(t, env.store, updateRoleSQL, "stranger", writeOrgID, person)
	wantAttachments(t, env.store, writeOrgID, person)
}
