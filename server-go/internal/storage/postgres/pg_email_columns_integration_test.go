//go:build integration

package postgres

import (
	"sort"
	"testing"
)

// addressColumns names every column that holds a person's address and what keeps it from outliving the account
// (EXC-1111d). A column added without an entry here fails the test below: say how it goes at 20 days, or why it
// is not an account's address, before it ships.
var addressColumns = map[string]string{
	"users.email":                         "the account row; deleted with the account",
	"studio_identities.email":             "cascades with the account",
	"studio_email_changes.old_email":      "cascades with the account",
	"studio_email_changes.new_email":      "cascades with the account",
	"pending_invites.email":               "an invitee's address, not an account's; dropped with the org or the sender",
	"email_invites.invitee_email":         "an invitee's address, not an account's; spent, or dropped by the inviter's undo",
	"email_verifications.email":           "deleted by the sweep at 20 days, and when expired for 20 days",
	"abuse_suspensions.email":             "hashed by the sweep at 20 days",
	"credit_notice_deliveries.recipient":  "hashed by the sweep at 20 days",
	"credit_grant_claims.claim_value":     "hashed by the sweep at 20 days (claim_kind email)",
	"ssh_tunnel_sessions.user_email_copy": "blanked by the sweep at 20 days",
	"audit_log.details":                   "address keys hashed by the sweep at 20 days",
	"credit_entries.details":              "terms version and amounts, no address",
	"credit_notice_events.details":        "counts and dates, no address",
	"monitoring_alert_settings.emails":    "the operator's alert recipients, not an account's",
}

func TestEveryColumnThatHoldsAnAddressHasARetentionRule(t *testing.T) {
	store := testStore(t)
	rows, err := store.db.Query(`SELECT table_name || '.' || column_name FROM information_schema.columns
		WHERE table_schema = current_schema() AND data_type IN ('text', 'character varying', 'ARRAY', 'jsonb', 'citext')
		  AND (column_name ~* '(e_?mail|recipient|invitee|claim_value|details)')
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var unruled, stale []string
	seen := map[string]bool{}
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatal(err)
		}
		seen[column] = true
		if _, ok := addressColumns[column]; !ok {
			unruled = append(unruled, column)
		}
	}
	for column := range addressColumns {
		if !seen[column] {
			stale = append(stale, column)
		}
	}
	sort.Strings(unruled)
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Fatalf("rules for columns that no longer exist or no longer match: %v", stale)
	}
	if len(unruled) > 0 {
		t.Fatalf("columns that may hold an address with no retention rule in addressColumns: %v", unruled)
	}
}
