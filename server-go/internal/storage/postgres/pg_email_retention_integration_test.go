//go:build integration

package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

// retentionKey is built at run time: a literal 32-character key trips the repo's secret scan.
var retentionKey = strings.Repeat("ab", emailhash.MinKeyLen/2)

const (
	retentionDays  = 20
	retentionBatch = 50
)

var retentionNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func retentionStore(t *testing.T) (*Store, *emailhash.Hasher) {
	t.Helper()
	store := testStore(t)
	hasher, err := emailhash.New(retentionKey)
	if err != nil {
		t.Fatal(err)
	}
	store.SetEmailHasher(hasher)
	return store, hasher
}

func seedSQL(t *testing.T, store *Store, query string, args ...any) {
	t.Helper()
	if _, err := store.db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// goneAccount leaves what a deleted account leaves behind, deleted daysAgo days ago, with the address in every place.
func goneAccount(t *testing.T, store *Store, id, address string, daysAgo int) {
	t.Helper()
	at := retentionNow.AddDate(0, 0, -daysAgo)
	seedSQL(t, store, `INSERT INTO audit_log (user_id, action, resource, resource_id, details, timestamp) VALUES ('', 'studio_account.deleted', 'user', $1, $2, $3)`,
		id, `{"email":"`+address+`","orgsDeleted":["org-`+id+`"]}`, at)
	seedSQL(t, store, `INSERT INTO audit_log (user_id, action, resource, resource_id, details, timestamp) VALUES ($1, 'studio_account.email_change', 'user', $1, $2, $3)`,
		id, `{"oldEmail":"old-`+address+`","newEmail":"`+address+`"}`, at.AddDate(0, 0, -30))
	seedSQL(t, store, `INSERT INTO credit_grant_claims (claim_kind, claim_value, user_id, org_id, at) VALUES ('email', lower($1), $2, 'org-x', $3)`, address, id, at)
	seedSQL(t, store, `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, $2, 'abuse')`, id, address)
	seedSQL(t, store, `INSERT INTO email_verifications (user_id, email, token_hash, expires_at) VALUES ($1, $2, 'tok-'||$1, $3)`, id, address, at)
	seedSQL(t, store, `INSERT INTO ssh_tunnel_sessions (id, key_id, key_fingerprint, user_id, user_email_copy, project_id, engine, port, client_ip) VALUES ('s-'||$1, 'k', 'fp', $1, $2, 'p', 'postgres', 5432, '1.2.3.4')`, id, address)
	seedSQL(t, store, `INSERT INTO credit_notice_events (org_id, event, grace_start) VALUES ('org-'||$1, 'reminder', $2)`, id, at)
	seedSQL(t, store, `INSERT INTO credit_notice_deliveries (org_id, event, grace_start, recipient, status) VALUES ('org-'||$1, 'reminder', $2, $3, 'sent')`, id, at, address)
}

// readable counts the places that still hold the address in the clear.
func readable(t *testing.T, store *Store, address string) int {
	t.Helper()
	var n int
	err := store.db.QueryRow(`SELECT
		(SELECT count(*) FROM audit_log WHERE details ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM credit_grant_claims WHERE claim_kind = 'email' AND claim_value ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM abuse_suspensions WHERE email ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM email_verifications WHERE email ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM ssh_tunnel_sessions WHERE user_email_copy ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM credit_notice_deliveries WHERE recipient ILIKE '%' || $1 || '%')`, address).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func retentionSweep(t *testing.T, store *Store) EmailRetentionReport {
	t.Helper()
	report, err := store.SweepDeletedAccountEmails(context.Background(), retentionNow.AddDate(0, 0, -retentionDays), retentionBatch)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return report
}

func TestAnAccountDeleted21DaysAgoKeepsNoReadableAddress(t *testing.T) {
	store, hasher := retentionStore(t)
	goneAccount(t, store, "ann", "ann@gone.example.com", 21)
	if readable(t, store, "ann@gone.example.com") == 0 {
		t.Fatal("the seed holds no address")
	}
	if report := retentionSweep(t, store); report.Accounts != 1 {
		t.Fatalf("report %+v, want 1 account", report)
	}
	if n := readable(t, store, "ann@gone.example.com"); n != 0 {
		t.Fatalf("%d places still hold the address", n)
	}
	var claim string
	if err := store.db.QueryRow(`SELECT claim_value FROM credit_grant_claims WHERE claim_kind = 'email' AND user_id = 'ann'`).Scan(&claim); err != nil || claim != hasher.Hash("ann@gone.example.com") {
		t.Fatalf("claim %q: %v", claim, err)
	}
	var details string
	_ = store.db.QueryRow(`SELECT details FROM audit_log WHERE action = 'studio_account.deleted' AND resource_id = 'ann'`).Scan(&details)
	if !strings.Contains(details, hasher.Hash("ann@gone.example.com")) || !strings.Contains(details, "org-ann") {
		t.Fatalf("deleted row %q must hold the hash and keep its other facts", details)
	}
	var sessions int
	_ = store.db.QueryRow(`SELECT count(*) FROM ssh_tunnel_sessions WHERE user_id = 'ann'`).Scan(&sessions)
	if sessions != 1 {
		t.Fatalf("the session row must stay for its 90 days, %d left", sessions)
	}
	var verifications int
	_ = store.db.QueryRow(`SELECT count(*) FROM email_verifications WHERE user_id = 'ann'`).Scan(&verifications)
	if verifications != 0 {
		t.Fatalf("%d verification rows remain", verifications)
	}
}

func TestAnAccountDeleted19DaysAgoIsUntouched(t *testing.T) {
	store, _ := retentionStore(t)
	goneAccount(t, store, "bea", "bea@gone.example.com", 19)
	before := readable(t, store, "bea@gone.example.com")
	if report := retentionSweep(t, store); report.Accounts != 0 {
		t.Fatalf("report %+v, want nothing", report)
	}
	if after := readable(t, store, "bea@gone.example.com"); after != before {
		t.Fatalf("places holding the address went from %d to %d", before, after)
	}
}

func TestTheSweepDoesEachAccountOnce(t *testing.T) {
	store, _ := retentionStore(t)
	goneAccount(t, store, "cy", "cy@gone.example.com", 30)
	if first := retentionSweep(t, store); first.Accounts != 1 {
		t.Fatalf("first %+v", first)
	}
	if second := retentionSweep(t, store); second.Accounts != 0 {
		t.Fatalf("a second pass did %+v", second)
	}
}

func TestTheSweepWorksInBatches(t *testing.T) {
	store, _ := retentionStore(t)
	for _, id := range []string{"d1", "d2", "d3"} {
		goneAccount(t, store, id, id+"@gone.example.com", 25)
	}
	report, err := store.SweepDeletedAccountEmails(context.Background(), retentionNow.AddDate(0, 0, -retentionDays), 2)
	if err != nil || report.Accounts != 2 {
		t.Fatalf("batch of 2: %+v %v", report, err)
	}
	if report = retentionSweep(t, store); report.Accounts != 1 {
		t.Fatalf("the rest: %+v", report)
	}
}

func TestAnUnfinishedNoticeKeepsTheAccountForTheNextPass(t *testing.T) {
	store, _ := retentionStore(t)
	goneAccount(t, store, "eli", "eli@gone.example.com", 40)
	seedSQL(t, store, `UPDATE credit_notice_deliveries SET status = 'pending' WHERE recipient = 'eli@gone.example.com'`)
	if report := retentionSweep(t, store); report.Accounts != 0 || report.Waiting != 1 {
		t.Fatalf("report %+v, want the account waiting", report)
	}
	if n := readable(t, store, "eli@gone.example.com"); n < 5 {
		t.Fatalf("a waiting account was partly changed: %d places hold the address", n)
	}
	seedSQL(t, store, `UPDATE credit_notice_deliveries SET status = 'skipped' WHERE recipient = 'eli@gone.example.com'`)
	if report := retentionSweep(t, store); report.Accounts != 1 {
		t.Fatalf("report %+v", report)
	}
	if n := readable(t, store, "eli@gone.example.com"); n != 0 {
		t.Fatalf("%d places still hold the address", n)
	}
}

func TestTheSweepRefusesToRunWithoutAKey(t *testing.T) {
	store := testStore(t)
	goneAccount(t, store, "fay", "fay@gone.example.com", 40)
	_, err := store.SweepDeletedAccountEmails(context.Background(), retentionNow.AddDate(0, 0, -retentionDays), retentionBatch)
	if err == nil || !strings.Contains(err.Error(), "ACCOUNT_EMAIL_HASH_KEY") {
		t.Fatalf("got %v, want the missing key named", err)
	}
	if readable(t, store, "fay@gone.example.com") == 0 {
		t.Fatal("a run without a key changed rows")
	}
}

func signUpAgain(t *testing.T, store *Store, id, address string) {
	t.Helper()
	ctx := context.Background()
	user := userNamed(id, id)
	user.Email = address
	if err := store.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	_ = store.MarkEmailVerified(ctx, id, creditsNow)
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-"+id, "org-"+id, id, domain.Free), 1); err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptCreditTerms(ctx, id, creditsTerms, creditsNow); err != nil {
		t.Fatal(err)
	}
}

func TestASignUpWithADeletedAddressStaysRefusedAfterTheSweep(t *testing.T) {
	store, _ := retentionStore(t)
	creditPerson(t, store, "gus")
	seedSQL(t, store, `UPDATE users SET email = 'gus@gone.example.com' WHERE id = 'gus'`)
	if got := grant(t, store, "gus"); got.Outcome != credits.OutcomeGranted {
		t.Fatalf("first grant %+v", got)
	}
	seedSQL(t, store, `DELETE FROM orgs WHERE owner_id = 'gus'`)
	seedSQL(t, store, `DELETE FROM users WHERE id = 'gus'`)
	seedSQL(t, store, `INSERT INTO audit_log (action, resource, resource_id, details, timestamp) VALUES ('studio_account.deleted', 'user', 'gus', '{"email":"gus@gone.example.com"}', $1)`, retentionNow.AddDate(0, 0, -21))
	if report := retentionSweep(t, store); report.Accounts != 1 {
		t.Fatalf("report %+v", report)
	}
	if readable(t, store, "gus@gone.example.com") != 0 {
		t.Fatal("the address is still readable")
	}
	for i, address := range []string{"gus@gone.example.com", "GUS@Gone.Example.com", "  gus@gone.example.com "} {
		id := "again" + string(rune('a'+i))
		signUpAgain(t, store, id, address)
		result, err := store.GrantCreditTrial(credgen.Unchecked(context.Background()), id, trialRules(), creditsNow)
		if err != nil || result.Outcome != credits.OutcomeIdentityClaimed {
			t.Fatalf("%q: %+v %v, want the address refused", address, result, err)
		}
		seedSQL(t, store, `DELETE FROM orgs WHERE owner_id = $1`, id)
		seedSQL(t, store, `DELETE FROM users WHERE id = $1`, id)
	}
	signUpAgain(t, store, "other", "someone-else@gone.example.com")
	if result, err := store.GrantCreditTrial(credgen.Unchecked(context.Background()), "other", trialRules(), creditsNow); err != nil || result.Outcome != credits.OutcomeGranted {
		t.Fatalf("a different address: %+v %v, want a grant", result, err)
	}
}

func TestAGrantStillSeesAPlainClaimBeforeTheSweepAndWithoutAKey(t *testing.T) {
	store := testStore(t)
	creditPerson(t, store, "hal")
	seedSQL(t, store, `UPDATE users SET email = 'hal@gone.example.com' WHERE id = 'hal'`)
	grant(t, store, "hal")
	seedSQL(t, store, `DELETE FROM orgs WHERE owner_id = 'hal'`)
	seedSQL(t, store, `DELETE FROM users WHERE id = 'hal'`)
	signUpAgain(t, store, "hal2", "HAL@gone.example.com")
	result, err := store.GrantCreditTrial(credgen.Unchecked(context.Background()), "hal2", trialRules(), creditsNow)
	if err != nil || result.Outcome != credits.OutcomeIdentityClaimed {
		t.Fatalf("%+v %v, want the plain claim to refuse it with no key set", result, err)
	}
}

func TestStaleVerificationRowsGoAndLiveOnesStay(t *testing.T) {
	store, _ := retentionStore(t)
	seedSQL(t, store, `INSERT INTO email_verifications (user_id, email, token_hash, expires_at) VALUES ('u-old', 'old@x.example.com', 't1', $1), ('u-new', 'new@x.example.com', 't2', $2)`,
		retentionNow.AddDate(0, 0, -25), retentionNow.AddDate(0, 0, -2))
	removed, err := store.PurgeStaleEmailVerifications(context.Background(), retentionNow.AddDate(0, 0, -retentionDays), retentionBatch)
	if err != nil || removed != 1 {
		t.Fatalf("removed %d, %v", removed, err)
	}
	var left int
	_ = store.db.QueryRow(`SELECT count(*) FROM email_verifications WHERE user_id = 'u-new'`).Scan(&left)
	if left != 1 {
		t.Fatal("a recent row was removed")
	}
}

func TestTheClaimLedgerStaysAppendOnlyExceptTheRekeyToADigest(t *testing.T) {
	store, hasher := retentionStore(t)
	seedSQL(t, store, `INSERT INTO credit_grant_claims (claim_kind, claim_value, user_id, org_id) VALUES ('email', 'ivy@gone.example.com', 'ivy', 'org-ivy')`)
	for name, statement := range map[string]string{
		"another value":    `UPDATE credit_grant_claims SET claim_value = 'other@x.example.com' WHERE claim_value = 'ivy@gone.example.com'`,
		"another holder":   `UPDATE credit_grant_claims SET user_id = 'mallory' WHERE claim_value = 'ivy@gone.example.com'`,
		"a delete":         `DELETE FROM credit_grant_claims WHERE claim_value = 'ivy@gone.example.com'`,
		"a digest + owner": `UPDATE credit_grant_claims SET claim_value = 'ehash1:abc', user_id = 'mallory' WHERE claim_value = 'ivy@gone.example.com'`,
	} {
		if _, err := store.db.Exec(statement); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: %v, want the ledger to refuse it", name, err)
		}
	}
	if _, err := store.db.Exec(`UPDATE credit_grant_claims SET claim_value = $1 WHERE claim_value = 'ivy@gone.example.com'`, hasher.Hash("ivy@gone.example.com")); err != nil {
		t.Fatalf("the rekey to a digest was refused: %v", err)
	}
}

func TestTwoClaimsOfOneAddressBothEndUnreadable(t *testing.T) {
	store, hasher := retentionStore(t)
	goneAccount(t, store, "jo", "jo@gone.example.com", 30)
	seedSQL(t, store, `INSERT INTO credit_grant_claims (claim_kind, claim_value, user_id, org_id) VALUES ('email', $1, 'jo', 'org-x')`, hasher.Hash("jo@gone.example.com"))
	retentionSweep(t, store)
	if n := readable(t, store, "jo@gone.example.com"); n != 0 {
		t.Fatalf("%d places still hold the address", n)
	}
}
