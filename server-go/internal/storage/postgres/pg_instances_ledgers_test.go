//go:build integration

package postgres

import "testing"

// A project's removal leaves the two ledgers an undo of a change of address reads (EXC-988): a pending
// SDK key revoke has to survive to be retried (auth answers 404 once the project's keys are gone, which
// clears it), and who gave a membership or role stays on the org's record.
func TestInstances_DeleteKeepsTheUndoLedgers(t *testing.T) {
	store := testStore(t)
	inst := instanceRow("proj-ledger01", "org-ledger")
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	seedProjectOwnedRows(t, store, inst.ProjectID)
	if _, err := store.DB().Exec(`INSERT INTO sdk_keys_made (project_id, org_slug, key_id, created_by, revoke_pending_at, revoke_next_at) VALUES ($1, 'org-ledger', 7, 'someone', now(), now())`, inst.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO member_grants (org_id, user_id, kind, project_id, previous, granted_by, granted_at) VALUES ($1||'-org', $1||'-user', 'project_member', $1, NULL, 'someone', now())`, inst.ProjectID); err != nil {
		t.Fatal(err)
	}

	if err := store.Delete(inst.ProjectID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, table := range []string{"sdk_keys_made", "member_grants"} {
		if left := syncInt(t, store, `SELECT count(*) FROM `+table+` WHERE project_id = $1`, inst.ProjectID); left != 1 {
			t.Errorf("%s holds %d row(s) for the deleted project, want the 1 an undo may still need", table, left)
		}
	}
}
