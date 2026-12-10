//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func iamObjectsExist(t *testing.T, store *Store) (tables, triggers int) {
	t.Helper()
	err := store.db.QueryRow(`SELECT
		(SELECT count(*) FROM pg_class WHERE relname IN ('iam_policies', 'iam_attachments')),
		(SELECT count(*) FROM pg_trigger WHERE tgname LIKE 'org_members_mirror_%')`).Scan(&tables, &triggers)
	if err != nil {
		t.Fatal(err)
	}
	return tables, triggers
}

// The down file restores the previous behaviour: no tables, no triggers, membership writes as before.
func TestIAMMigrationUpDownUp(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := context.Background()
	seedOrgWithOwner(t, store, "org-cycle", owner)
	if tables, triggers := iamObjectsExist(t, store); tables != 2 || triggers != 3 {
		t.Fatalf("after up: %d tables, %d triggers", tables, triggers)
	}
	if err := store.migrateTo(beforeIAM); err != nil {
		t.Fatalf("down: %v", err)
	}
	if tables, triggers := iamObjectsExist(t, store); tables != 0 || triggers != 0 {
		t.Fatalf("after down: %d tables, %d triggers left", tables, triggers)
	}
	addInvitee(t, store, "u-cycle")
	if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-cycle", UserID: "u-cycle", Role: domain.OrgRoleAdmin}); err != nil {
		t.Fatalf("a member write after down: %v", err)
	}
	change := storage.MemberChange{OrgID: "org-cycle", ActorID: owner, UserID: "u-cycle"}
	// The down walked past the service account tables too, so the role change is the statement the previous
	// release ran; this release's UpdateOrgMemberRole also revokes service account keys and needs those tables.
	mustExec(t, store, `UPDATE org_members SET role = $1 WHERE org_id = $2 AND user_id = $3`, domain.OrgRoleViewer, "org-cycle", "u-cycle")
	if err := store.migrateTo(iamMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if drift := reconcile(t, store); drift != (IAMDrift{Missing: 2}) {
		t.Fatalf("backfill after the second up = %+v, want 2 missing", drift)
	}
	wantAttachments(t, store, "org-cycle", "u-cycle", mirrorOf(viewerPolicy))
	if err := store.migrateToLatest(); err != nil {
		t.Fatalf("up to the latest: %v", err)
	}
	if err := store.RemoveOrgMember(ctx, change); err != nil {
		t.Fatal(err)
	}
	wantAttachments(t, store, "org-cycle", "u-cycle")
}

// The migration copies no rows: members that exist before it have no mirror until the reconcile runs.
func TestIAMMigrationOnADatabaseThatAlreadyHasMembers(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-before", owner)
	if err := store.migrateTo(beforeIAM); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"u-before-1", "u-before-2"} {
		addInvitee(t, store, id)
		mustExec(t, store, insertMemberSQL, "org-before", id, domain.OrgRoleDeveloper)
	}
	members := countRows(t, store, "org_members")
	if err := store.migrateTo(iamMigration); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, store, "iam_attachments"); got != 0 {
		t.Fatalf("the migration copied %d rows", got)
	}
	if got := countRows(t, store, "org_members"); got != members {
		t.Fatalf("org_members went from %d to %d rows", members, got)
	}
	if drift := reconcile(t, store); drift != (IAMDrift{Missing: members}) {
		t.Fatalf("backfill = %+v, want %d missing", drift, members)
	}
}

func TestAttachmentConstraints(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-c1", owner)
	seedOrgWithOwner(t, store, "org-c2", owner)
	const policyDoc = `'{"version":1,"statements":[]}'`
	mustExec(t, store, `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-c1', 'org-c1', 'p', `+policyDoc+`, false)`)
	cases := map[string]string{
		"policy id without the prefix":  `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('x-1', 'org-c1', 'q', ` + policyDoc + `, false)`,
		"duplicate policy name":         `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-c1b', 'org-c1', 'p', ` + policyDoc + `, false)`,
		"both managed and custom":       `INSERT INTO iam_attachments (org_id, user_id, managed_policy, custom_policy_id) VALUES ('org-c1', 'u1', 'ViewerAccess', 'pol-c1')`,
		"neither managed nor custom":    `INSERT INTO iam_attachments (org_id, user_id) VALUES ('org-c1', 'u1')`,
		"scope that names no project":   `INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope) VALUES ('org-c1', 'u1', 'ViewerAccess', 'db-1')`,
		"mirror row with a scope":       `INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope, source) VALUES ('org-c1', 'u1', 'ViewerAccess', 'project/prj-a', 'mirror')`,
		"mirror row of a custom policy": `INSERT INTO iam_attachments (org_id, user_id, custom_policy_id, source) VALUES ('org-c1', 'u1', 'pol-c1', 'mirror')`,
		"another org's policy":          `INSERT INTO iam_attachments (org_id, user_id, custom_policy_id) VALUES ('org-c2', 'u1', 'pol-c1')`,
		"unknown source":                `INSERT INTO iam_attachments (org_id, user_id, managed_policy, source) VALUES ('org-c1', 'u1', 'ViewerAccess', 'api')`,
		"unknown user":                  `INSERT INTO iam_attachments (org_id, user_id, managed_policy) VALUES ('org-c1', 'nobody', 'ViewerAccess')`,
		"oversized document":            `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-big', 'org-c1', 'big', jsonb_build_object('x', repeat('a', 17000)), false)`,
	}
	addInvitee(t, store, "u1")
	for name, query := range cases {
		if _, err := store.db.Exec(query); err == nil {
			t.Errorf("%s: the insert was accepted", name)
		}
	}
	mustExec(t, store, `INSERT INTO iam_attachments (org_id, user_id, custom_policy_id) VALUES ('org-c1', 'u1', 'pol-c1')`)
	if _, err := store.db.Exec(`INSERT INTO iam_attachments (org_id, user_id, custom_policy_id) VALUES ('org-c1', 'u1', 'pol-c1')`); err == nil {
		t.Error("the same attachment twice was accepted")
	}
	mustExec(t, store, `DELETE FROM iam_policies WHERE id = 'pol-c1'`)
	if got := countRows(t, store, "iam_attachments WHERE custom_policy_id IS NOT NULL"); got != 0 {
		t.Fatalf("deleting a policy left %d attachments", got)
	}
}
