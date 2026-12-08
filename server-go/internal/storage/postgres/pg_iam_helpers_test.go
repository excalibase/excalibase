//go:build integration

package postgres

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	iamMigration     = 177
	beforeIAM        = iamMigration - 1
	viewerPolicy     = "ViewerAccess"
	developerPolicy  = "DeveloperAccess"
	adminPolicy      = "AdminAccess"
	ownerPolicy      = "OwnerAccess"
	mirrorSource     = "mirror"
	iamSource        = "iam"
	insertMemberSQL  = `INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, $3)`
	insertManagedSQL = `INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope, source) VALUES ($1, $2, $3, $4, $5)`
)

// seedOrgWithOwner makes an org whose owner is the test's first user, through the real create path.
func seedOrgWithOwner(t *testing.T, store *Store, orgID, owner string) {
	t.Helper()
	if err := store.CreateOrgWithOwner(context.Background(), ownedOrg(orgID, orgID, owner, domain.Free), 0); err != nil {
		t.Fatalf("create org %s: %v", orgID, err)
	}
}

// execWithoutTriggers runs a write the way a restore or a replica apply does,
// with user triggers off, to make the drift the reconcile exists for.
func execWithoutTriggers(t *testing.T, store *Store, query string, args ...any) {
	t.Helper()
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// attachmentsOf lists one person's attachments in an org as "source:policy:scope", sorted.
func attachmentsOf(t *testing.T, store *Store, orgID, userID string) []string {
	t.Helper()
	rows, err := store.db.Query(`SELECT source, COALESCE(managed_policy, custom_policy_id), scope
		FROM iam_attachments WHERE org_id = $1 AND user_id = $2`, orgID, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var source, policy, scope string
		if err := rows.Scan(&source, &policy, &scope); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Join([]string{source, policy, scope}, ":"))
	}
	sort.Strings(out)
	return out
}

func wantAttachments(t *testing.T, store *Store, orgID, userID string, want ...string) {
	t.Helper()
	got := attachmentsOf(t, store, orgID, userID)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("attachments of %s in %s = %v, want %v", userID, orgID, got, want)
	}
}

func mirrorOf(policy string) string { return mirrorSource + ":" + policy + ":*" }

func countRows(t *testing.T, store *Store, table string) int {
	t.Helper()
	var n int
	if err := store.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
