//go:build integration

package postgres

import (
	"context"
	"sort"
	"testing"
)

// Why each table that points at a user holds no way into the account, so an undo
// of a change of address leaves it (EXC-988). A new table that points at a user
// fails TestEveryTableThatPointsAtAUserIsClassified until it is handled in
// userCredentialKinds or named here.
var notUserCredentials = map[string]string{
	"abuse_org_closures":        "abuse record about the account",
	"abuse_review":              "abuse record about the account",
	"abuse_suspension_apps":     "abuse record about the account",
	"abuse_suspensions":         "abuse record about the account",
	"abuse_triage":              "abuse record about the account",
	"account_deletions":         "the account's own deletion, and one cannot be started while a change of address can still be undone (refuseOpenEmailUndo at the request and at the confirmation), so none is the mover's; a cancel link only restores the account",
	"account_email_retention":   "holds an id and the time its address was made unreadable (EXC-1111d); no address, opens nothing",
	"app_deploys":               "names who started a deploy; opens nothing",
	"app_net_hourly":            "traffic metering",
	"app_net_samples":           "traffic metering",
	"app_previews":              "names who made a preview; opens nothing",
	"audit_log":                 "history",
	"backfill_jobs":             "names who started a job; opens nothing",
	"credit_bulk_campaigns":     "credit bookkeeping: names the admin who ran a campaign; opens nothing",
	"credit_bulk_grants":        "credit bookkeeping: names the owner a grant waits for; opens nothing",
	"credit_grant_claims":       "credit bookkeeping",
	"credit_terms_acceptances":  "credit bookkeeping",
	"credit_waitlist":           "credit bookkeeping",
	"database_endpoint_bans":    "names who banned an address; opens nothing",
	"database_instances":        "ownership of a resource, reached only through a credential",
	"database_major_upgrades":   "names who asked for an upgrade; opens nothing",
	"egress_caps":               "traffic metering",
	"iam_policies":              "a policy grants nothing until attached; attachments the mover gave are taken back",
	"orgs":                      "ownership of a resource, reached only through a credential",
	"project_audit":             "history",
	"project_ssh_tunnel":        "names who changed a setting; opens nothing",
	"projects":                  "ownership of a resource, reached only through a credential",
	"service_accounts":          "an account is reached only through its keys, which service_account_keys revokes",
	"site_builds":               "names who asked for a build; opens nothing",
	"site_deploys":              "names who deployed; opens nothing",
	"site_git_grants":           "proof of access to a git repository for site builds; signs nobody in",
	"site_git_states":           "a git provider round trip that ends in a site_git_grants row; signs nobody in",
	"site_hostnames":            "names who added a hostname; opens nothing",
	"site_previews":             "names who made a preview; opens nothing",
	"sites":                     "names who made a site; opens nothing",
	"ssh_auth_events":           "history",
	"ssh_edge_bans":             "a ban of a source address that names who set it; opens nothing, it only keeps an address out",
	"ssh_tunnel_sessions":       "a tunnel record; the gate rechecks the key, which ssh_keys revokes",
	"storage_objects":           "ownership of stored files",
	"studio_email_changes":      "the change itself; RevertStudioEmailChange spends it and drops open ones",
	"studio_notices":            "names who posted a notice; opens nothing",
	"studio_oauth_states":       "only a trust check names a user here; it signs nobody in",
	"studio_passwordless_users": "marks an account with no password of its own; opens nothing",
	"trust_audit":               "history",
	"trust_claims":              "trust bookkeeping",
	"trust_verifications":       "trust bookkeeping",
	"user_trust":                "trust bookkeeping",
}

// userPointerTablesSQL finds every table with a foreign key to users or a column named as one.
const userPointerTablesSQL = `SELECT DISTINCT table_name FROM (
	SELECT c.table_name FROM information_schema.columns c
	 WHERE c.table_schema = 'public' AND (c.column_name IN ('user_id', 'created_by', 'invited_by', 'owner_id', 'requested_by', 'updated_by', 'revoked_by', 'actor_id')
	    OR c.column_name LIKE '%\_user\_id' OR c.column_name LIKE '%\_by\_user')
	UNION
	SELECT tc.table_name FROM information_schema.table_constraints tc
	  JOIN information_schema.constraint_column_usage ccu ON ccu.constraint_name = tc.constraint_name AND ccu.constraint_schema = tc.constraint_schema
	 WHERE tc.constraint_type = 'FOREIGN KEY' AND tc.table_schema = 'public' AND ccu.table_name = 'users'
) AS pointers WHERE table_name <> 'users' ORDER BY table_name`

func registeredCredentialTables() map[string]bool {
	tables := map[string]bool{}
	for _, kind := range userCredentialKinds {
		for _, table := range kind.tables {
			tables[table] = true
		}
	}
	return tables
}

// The registry: every table that points at a user is either a credential the
// undo takes or named, with a reason, as holding none.
func TestEveryTableThatPointsAtAUserIsClassified(t *testing.T) {
	store := testStore(t)
	rows, err := store.db.QueryContext(context.Background(), userPointerTablesSQL)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	taken := registeredCredentialTables()
	found := map[string]bool{}
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		found[table] = true
		if !taken[table] && notUserCredentials[table] == "" {
			t.Errorf("%s points at a user: take it in userCredentialKinds or name it in notUserCredentials with why it opens nothing", table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var stale []string
	for table := range taken {
		if !found[table] {
			stale = append(stale, table)
		}
	}
	for table := range notUserCredentials {
		if !found[table] {
			stale = append(stale, table)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("classified tables that no longer point at a user: %v", stale)
	}
}

// A table is a credential or not, never both.
func TestNoTableIsBothACredentialAndNot(t *testing.T) {
	for table := range registeredCredentialTables() {
		if reason, ok := notUserCredentials[table]; ok {
			t.Errorf("%s is taken by the undo and also named as no credential (%s)", table, reason)
		}
	}
}
