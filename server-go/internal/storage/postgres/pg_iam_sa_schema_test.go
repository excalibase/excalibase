//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	saGrantColumns = `INSERT INTO iam_service_account_attachments (org_id, service_account_id, managed_policy, custom_policy_id, scope) VALUES `
	saPolicyDoc    = `'{"version":1,"statements":[]}'`
)

// An attachment of a service account is exactly one policy, in the account's own org, for an account that
// exists, and it is never a person's row: the two principals sit in different tables, so neither a user id
// nor a missing one can stand where the account goes.
func TestServiceAccountAttachmentConstraints(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-s1", owner)
	seedOrgWithOwner(t, store, "org-s2", owner)
	account := seedServiceAccount(t, store, "org-s1", "deployer")
	mustExec(t, store, `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-s1', 'org-s1', 'p', `+saPolicyDoc+`, false)`)
	mustExec(t, store, `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-s2', 'org-s2', 'p', `+saPolicyDoc+`, false)`)
	cases := map[string]string{
		"neither policy":                  saGrantColumns + `('org-s1', '` + account + `', NULL, NULL, '*')`,
		"both policies":                   saGrantColumns + `('org-s1', '` + account + `', 'ViewerAccess', 'pol-s1', '*')`,
		"no account":                      saGrantColumns + `('org-s1', NULL, 'ViewerAccess', NULL, '*')`,
		"a user id in the account column": saGrantColumns + `('org-s1', '` + owner + `', 'ViewerAccess', NULL, '*')`,
		"an account of another org":       saGrantColumns + `('org-s2', '` + account + `', 'ViewerAccess', NULL, '*')`,
		"an account that does not exist":  saGrantColumns + `('org-s1', 'sa-nobody', 'ViewerAccess', NULL, '*')`,
		"another org's policy":            saGrantColumns + `('org-s1', '` + account + `', NULL, 'pol-s2', '*')`,
		"a scope that names no project":   saGrantColumns + `('org-s1', '` + account + `', 'ViewerAccess', NULL, 'db-1')`,
		"an org that does not exist":      saGrantColumns + `('org-none', '` + account + `', 'ViewerAccess', NULL, '*')`,
	}
	for name, query := range cases {
		if _, err := store.db.Exec(query); err == nil {
			t.Errorf("%s: the insert was accepted", name)
		}
	}
	if _, err := store.db.Exec(`INSERT INTO iam_attachments (org_id, user_id, managed_policy) VALUES ('org-s1', $1, 'ViewerAccess')`, account); err == nil {
		t.Error("an account id stood where a user goes in a person's attachment")
	}
	mustExec(t, store, saGrantColumns+`('org-s1', '`+account+`', 'ViewerAccess', NULL, '*')`)
	mustExec(t, store, saGrantColumns+`('org-s1', '`+account+`', NULL, 'pol-s1', 'project/prj-a')`)
	if _, err := store.db.Exec(saGrantColumns + `('org-s1', '` + account + `', 'ViewerAccess', NULL, '*')`); err == nil {
		t.Error("the same attachment twice was accepted")
	}
}

func TestServiceAccountAttachmentsGoWithTheAccountAndTheOrg(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-g1", owner)
	seedOrgWithOwner(t, store, "org-g2", owner)
	kept := seedServiceAccount(t, store, "org-g1", "kept")
	deleted := seedServiceAccount(t, store, "org-g1", "deleted")
	other := seedServiceAccount(t, store, "org-g2", "other")
	mustExec(t, store, `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-g1', 'org-g1', 'p', `+saPolicyDoc+`, false)`)
	for _, row := range [][2]string{{"org-g1", kept}, {"org-g1", deleted}, {"org-g2", other}} {
		mustExec(t, store, saGrantColumns+`($1, $2, 'ViewerAccess', NULL, '*')`, row[0], row[1])
	}
	mustExec(t, store, saGrantColumns+`('org-g1', $1, NULL, 'pol-g1', '*')`, deleted)
	if err := store.DeleteServiceAccount(context.Background(), "org-g1", deleted); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, store, "iam_service_account_attachments WHERE service_account_id = '"+deleted+"'"); got != 0 {
		t.Fatalf("deleting the account left %d attachments", got)
	}
	if got := countRows(t, store, "iam_service_account_attachments"); got != 2 {
		t.Fatalf("deleting one account left %d attachments, want 2", got)
	}
	mustExec(t, store, `DELETE FROM orgs WHERE id = 'org-g2'`)
	if got := countRows(t, store, "iam_service_account_attachments WHERE org_id = 'org-g2'"); got != 0 {
		t.Fatalf("deleting the org left %d attachments", got)
	}
	mustExec(t, store, saGrantColumns+`('org-g1', $1, NULL, 'pol-g1', '*')`, kept)
	mustExec(t, store, `DELETE FROM orgs WHERE id = 'org-g1'`)
	if got := countRows(t, store, "iam_service_account_attachments"); got != 0 {
		t.Fatalf("deleting an org whose policy is held left %d attachments", got)
	}
}

// The previous release deletes a policy after looking only at person attachments. The database refuses when an
// account still holds it, so a deny is never cascaded away silently.
func TestPolicyDeleteOfThePreviousReleaseIsRefusedWhileAnAccountHoldsIt(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-d", owner)
	account := seedServiceAccount(t, store, "org-d", "holder")
	mustExec(t, store, `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-d', 'org-d', 'p', `+saPolicyDoc+`, false)`)
	mustExec(t, store, saGrantColumns+`('org-d', $1, NULL, 'pol-d', '*')`, account)
	if _, err := store.db.Exec(deletePolicySQL, "pol-d", "org-d"); err == nil {
		t.Fatal("a policy held by a service account was deleted")
	}
	mustExec(t, store, `DELETE FROM iam_service_account_attachments`)
	mustExec(t, store, deletePolicySQL, "pol-d", "org-d")
}

// The previous release's rows, trigger and reconcile do not see service account rows and do not trip over them.
func TestPreviousReleaseLeavesServiceAccountAttachmentsAlone(t *testing.T) {
	env := newIAMEnv(t)
	account := seedServiceAccount(t, env.store, writeOrgID, "bystander")
	held := env.policy("held", false)
	mustExec(t, env.store, saGrantColumns+`($1, $2, 'AdminAccess', NULL, '*')`, writeOrgID, account)
	mustExec(t, env.store, saGrantColumns+`($1, $2, NULL, $3, 'project/prj-a')`, writeOrgID, account, held)
	person := env.member("u-old", domain.OrgRoleDeveloper)

	steps := []struct {
		name string
		run  func()
	}{
		{"reconcile", func() { reconcile(t, env.store) }},
		{"an old role update", func() { mustExec(t, env.store, updateRoleSQL, domain.OrgRoleAdmin, writeOrgID, person) }},
		{"an old member delete", func() { mustExec(t, env.store, deleteRowSQL, writeOrgID, person) }},
		{"an old stale mirror insert", func() { mustExec(t, env.store, insertManagedSQL, writeOrgID, person, viewerPolicy, "*", mirrorSource) }},
		{"reconcile of the stale row", func() { reconcile(t, env.store) }},
		{"an old member re-add", func() { mustExec(t, env.store, insertRowSQL, writeOrgID, person, domain.OrgRoleViewer) }},
		{"an old wipe of a user", func() { mustExec(t, env.store, wipeSQL, writeOrgID, person) }},
		{"drift repair", func() {
			execWithoutTriggers(t, env.store, deleteRowSQL, writeOrgID, person)
			reconcile(t, env.store)
		}},
		{"a user delete cascade", func() { mustExec(t, env.store, `DELETE FROM users WHERE id = $1`, person) }},
		{"an old drifted restore", func() {
			seedDriftedMember(t, env.store, writeOrgID, "u-old-2", domain.OrgRoleViewer)
			reconcile(t, env.store)
		}},
	}
	for _, step := range steps {
		step.run()
		if got := countRows(t, env.store, "iam_service_account_attachments WHERE service_account_id = '"+account+"'"); got != 2 {
			t.Fatalf("after %s the account holds %d attachments, want 2", step.name, got)
		}
	}
	if drift := reconcile(t, env.store); drift.Total() != 0 {
		t.Fatalf("service account rows count as drift: %+v", drift)
	}
}

// An old edit of a policy an account holds fails, so it cannot widen what the account holds unjudged; the
// edit of a policy nobody holds, and the store's own edit, go through.
func TestPreviousReleasePolicyEditIsRefusedWhileAnAccountHoldsTheDocument(t *testing.T) {
	env := newIAMEnv(t)
	account := seedServiceAccount(t, env.store, writeOrgID, "editor-held")
	held, free := env.policy("held", false), env.policy("free", false)
	mustExec(t, env.store, saGrantColumns+`($1, $2, NULL, $3, '*')`, writeOrgID, account, held)
	const newDocument = `{"version":1,"statements":[{"effect":"allow","actions":["app:Get","app:List"],"resources":["*"]}]}`
	if _, err := env.store.db.Exec(updatePolicySQL, newDocument, held, writeOrgID); err == nil {
		t.Fatal("an edit outside the store changed a policy an account holds")
	}
	mustExec(t, env.store, updatePolicySQL, newDocument, free, writeOrgID)
	if _, err := env.store.db.Exec(`UPDATE iam_policies SET name = 'renamed' WHERE id = $1`, held); err != nil {
		t.Fatalf("a rename of a held policy: %v", err)
	}
}

// Down removes the table and the guard and leaves the previous schema; up again brings them back.
func TestServiceAccountAttachmentsMigrationUpDownUp(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	account := seedServiceAccount(t, env.store, writeOrgID, "cycler")
	mustExec(t, env.store, saGrantColumns+`($1, $2, 'ViewerAccess', NULL, '*')`, writeOrgID, account)
	held := env.policy("held", false)
	if err := env.store.migrateTo(serviceAccountsMigration); err != nil {
		t.Fatalf("down: %v", err)
	}
	var left int
	if err := env.store.db.QueryRow(`SELECT (SELECT count(*) FROM pg_class WHERE relname IN ('iam_service_account_attachments', 'service_accounts_id_org'))
		+ (SELECT count(*) FROM pg_trigger WHERE tgname = 'iam_policies_guard_held_edit')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after down %d objects remain, %v", left, err)
	}
	mustExec(t, env.store, updatePolicySQL, allowDocument, held, writeOrgID)
	if err := env.store.migrateTo(serviceAccountPoliciesMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := countRows(t, env.store, "iam_service_account_attachments"); got != 0 {
		t.Fatalf("the table came back with %d rows", got)
	}
}

const (
	serviceAccountsMigration        = 179
	serviceAccountPoliciesMigration = 180
)
