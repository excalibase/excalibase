//go:build integration

package postgres

import (
	"context"
	"strings"
	"testing"
	"time"
)

const hashAfterDays = 9

// stuckAddresses are the addresses a stuck account's own rows hold: the current one, the sign-in identity's and
// the former one.
func stuckAddresses(id string) []string {
	return []string{id + "@stuck.example.com", id + "@oauth.example.com", id + "@former.example.com"}
}

// stuckAccount is an account whose deletion was asked daysAgo days ago and is still pending.
func stuckAccount(t *testing.T, store *Store, id string, daysAgo int) {
	t.Helper()
	at := retentionNow.AddDate(0, 0, -daysAgo)
	a := stuckAddresses(id)
	user := userNamed(id, id)
	user.Email = a[0]
	if err := store.CreateUser(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	seedSQL(t, store, `INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at) VALUES ($1, 'pending', $1, $2, $2)`, id, at)
	seedSQL(t, store, `INSERT INTO studio_identities (provider, subject, user_id, email) VALUES ('github', 'sub-'||$1, $1, $2)`, id, a[1])
	seedSQL(t, store, `INSERT INTO studio_email_changes (user_id, old_email, new_email, token_hash, expires_at) VALUES ($1, $2, $3, 'change-'||$1, $4)`, id, a[2], a[0], at)
	seedSQL(t, store, `INSERT INTO audit_log (user_id, action, resource, resource_id, details, timestamp) VALUES ($1, 'studio_account.email_change', 'user', $1, $2, $3)`,
		id, `{"oldEmail":"`+a[2]+`","newEmail":"`+a[0]+`"}`, at)
	seedSQL(t, store, `INSERT INTO credit_grant_claims (claim_kind, claim_value, user_id, org_id, at) VALUES ('email', $2, $1, 'org-x', $3)`, id, a[0], at)
}

// noticeTo leaves a credit notice delivery to an address.
func noticeTo(t *testing.T, store *Store, address, status string) {
	t.Helper()
	seedSQL(t, store, `INSERT INTO credit_notice_events (org_id, event, grace_start) VALUES ('org-n', 'reminder', $1)`, retentionNow)
	seedSQL(t, store, `INSERT INTO credit_notice_deliveries (org_id, event, grace_start, recipient, status) VALUES ('org-n', 'reminder', $1, $2, $3)`, retentionNow, address, status)
}

// plainPlaces counts the rows that still hold one of the account's addresses in the clear.
func plainPlaces(t *testing.T, store *Store, id string) int {
	t.Helper()
	total := 0
	for _, address := range stuckAddresses(id) {
		var n int
		err := store.db.QueryRow(`SELECT
			(SELECT count(*) FROM users u WHERE to_jsonb(u)::text ILIKE '%' || $1 || '%')
			+ (SELECT count(*) FROM studio_identities i WHERE to_jsonb(i)::text ILIKE '%' || $1 || '%')
			+ (SELECT count(*) FROM studio_email_changes c WHERE to_jsonb(c)::text ILIKE '%' || $1 || '%')
			+ (SELECT count(*) FROM audit_log WHERE details ILIKE '%' || $1 || '%')
			+ (SELECT count(*) FROM credit_grant_claims WHERE claim_value ILIKE '%' || $1 || '%')
			+ (SELECT count(*) FROM credit_notice_deliveries WHERE recipient ILIKE '%' || $1 || '%')`, address).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}

func stuckSweep(ctx context.Context, store *Store) (EmailRetentionReport, error) {
	return store.SweepDeletedAccountEmails(ctx, retentionNow.AddDate(0, 0, -hashAfterDays), retentionBatch)
}

func marked(t *testing.T, store *Store, id string) bool {
	t.Helper()
	var found bool
	if err := store.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM account_email_retention WHERE user_id = $1)`, id).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

func textOf(t *testing.T, store *Store, query string, args ...any) string {
	t.Helper()
	var value string
	if err := store.db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return value
}

func TestAStuckAccountIsHashedOnDay9FromItsRequest(t *testing.T) {
	store, hasher := retentionStore(t)
	stuckAccount(t, store, "kim", hashAfterDays)
	a := stuckAddresses("kim")
	noticeTo(t, store, a[1], "sent") // an address only the sign-in identity holds
	if n := plainPlaces(t, store, "kim"); n < 7 {
		t.Fatalf("the seed holds the address in %d places only", n)
	}

	report, err := stuckSweep(context.Background(), store)
	if err != nil || report.Accounts != 1 {
		t.Fatalf("report %+v, %v", report, err)
	}
	if n := plainPlaces(t, store, "kim"); n != 0 {
		t.Fatalf("%d places still hold an address", n)
	}
	for name, got := range map[string]struct{ value, address string }{
		"users":          {textOf(t, store, `SELECT email FROM users WHERE id = 'kim'`), a[0]},
		"identity":       {textOf(t, store, `SELECT email FROM studio_identities WHERE user_id = 'kim'`), a[1]},
		"former address": {textOf(t, store, `SELECT old_email FROM studio_email_changes WHERE user_id = 'kim'`), a[2]},
		"new address":    {textOf(t, store, `SELECT new_email FROM studio_email_changes WHERE user_id = 'kim'`), a[0]},
	} {
		if got.value != hasher.Hash(got.address) {
			t.Errorf("%s holds %q, want the digest of %s", name, got.value, got.address)
		}
	}
	if status := textOf(t, store, `SELECT status FROM account_deletions WHERE user_id = 'kim'`); status != "pending" || !marked(t, store, "kim") {
		t.Fatalf("status %q, marked %v: want the deletion still pending and the account marked", status, marked(t, store, "kim"))
	}
}

func TestAStuckAccountAskedOnDay8IsUntouched(t *testing.T) {
	store, _ := retentionStore(t)
	stuckAccount(t, store, "lee", hashAfterDays-1)
	before := plainPlaces(t, store, "lee")
	report, err := stuckSweep(context.Background(), store)
	if err != nil || report.Accounts != 0 {
		t.Fatalf("report %+v, %v", report, err)
	}
	if after := plainPlaces(t, store, "lee"); after != before || marked(t, store, "lee") {
		t.Fatalf("places went from %d to %d, marked %v", before, after, marked(t, store, "lee"))
	}
}

func TestAlreadyHashedRowsOfAStuckAccountAreLeftAlone(t *testing.T) {
	store, hasher := retentionStore(t)
	stuckAccount(t, store, "max", 30)
	a := stuckAddresses("max")
	seedSQL(t, store, `UPDATE users SET email = $1 WHERE id = 'max'`, hasher.Hash(a[0]))
	seedSQL(t, store, `UPDATE studio_identities SET email = $1 WHERE user_id = 'max'`, hasher.Hash(a[1]))

	if report, err := stuckSweep(context.Background(), store); err != nil || report.Accounts != 1 {
		t.Fatalf("report %+v, %v", report, err)
	}
	if got := textOf(t, store, `SELECT email FROM users WHERE id = 'max'`); got != hasher.Hash(a[0]) {
		t.Fatalf("users.email %q was hashed a second time", got)
	}
	if got := textOf(t, store, `SELECT email FROM studio_identities WHERE user_id = 'max'`); got != hasher.Hash(a[1]) {
		t.Fatalf("identity email %q was hashed a second time", got)
	}
	if report, err := stuckSweep(context.Background(), store); err != nil || report.Accounts != 0 {
		t.Fatalf("a second pass did %+v, %v", report, err)
	}
}

func TestASecondStuckAccountOfOneAddressKeepsItsDigestApart(t *testing.T) {
	store, hasher := retentionStore(t)
	stuckAccount(t, store, "ned", 12)
	address := stuckAddresses("ned")[0]
	holder := userNamed("first", "first")
	holder.Email = hasher.Hash(address)
	if err := store.CreateUser(context.Background(), holder); err != nil {
		t.Fatal(err)
	}
	if report, err := stuckSweep(context.Background(), store); err != nil || report.Accounts != 1 {
		t.Fatalf("report %+v, %v", report, err)
	}
	if got := textOf(t, store, `SELECT email FROM users WHERE id = 'ned'`); got != hasher.Hash(address)+":ned" {
		t.Fatalf("users.email %q, want the digest and the account id", got)
	}
}

// An account listed as pending can be restored or purged before the sweep locks it.
func TestAnAccountNoLongerPendingWhenLockedIsNotTouched(t *testing.T) {
	store, _ := retentionStore(t)
	stuckAccount(t, store, "ola", 12)
	seedSQL(t, store, `UPDATE account_deletions SET status = 'restoring' WHERE user_id = 'ola'`)
	before := plainPlaces(t, store, "ola")
	for _, id := range []string{"ola", "purged-meanwhile"} {
		outcome, err := store.makeAccountUnreadable(context.Background(), deletedAccount{userID: id, requestedAt: retentionNow, pending: true})
		if err != nil || outcome != retentionMoved || marked(t, store, id) {
			t.Fatalf("%s: outcome %d, %v, marked %v", id, outcome, err, marked(t, store, id))
		}
	}
	if after := plainPlaces(t, store, "ola"); after != before {
		t.Fatalf("places went from %d to %d", before, after)
	}
}

func TestAnUnsentNoticeLeavesAStuckAccountWhollyPlain(t *testing.T) {
	store, _ := retentionStore(t)
	stuckAccount(t, store, "pia", 12)
	noticeTo(t, store, stuckAddresses("pia")[1], "pending")
	before := plainPlaces(t, store, "pia")
	report, err := stuckSweep(context.Background(), store)
	if err != nil || report.Waiting != 1 || report.Accounts != 0 {
		t.Fatalf("report %+v, %v: want the account waiting for its notice", report, err)
	}
	if after := plainPlaces(t, store, "pia"); after != before || marked(t, store, "pia") {
		t.Fatalf("places went from %d to %d, marked %v", before, after, marked(t, store, "pia"))
	}
}

// refuseUpdates makes the database refuse any update of a column, naming the old value as a constraint would.
func refuseUpdates(t *testing.T, store *Store, table, column string) {
	t.Helper()
	seedSQL(t, store, `CREATE FUNCTION refuse_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused %', to_jsonb(OLD)::text; END $$`)
	seedSQL(t, store, `CREATE TRIGGER refuse_write BEFORE UPDATE OF `+column+` ON `+table+` FOR EACH ROW EXECUTE FUNCTION refuse_write()`)
}

// A failing step reports which one, without the database's words, and the whole account is rolled back.
func TestAFailingStepLeavesAStuckAccountUnchangedAndNamesNoAddress(t *testing.T) {
	rename := func(table, column string) func(*testing.T, *Store) {
		return func(t *testing.T, store *Store) {
			seedSQL(t, store, `ALTER TABLE `+table+` RENAME COLUMN `+column+` TO moved_away`)
		}
	}
	refuse := func(table, column string) func(*testing.T, *Store) {
		return func(t *testing.T, store *Store) { refuseUpdates(t, store, table, column) }
	}
	for name, c := range map[string]struct {
		breakIt func(*testing.T, *Store)
		want    []string
	}{
		"listing":          {rename("account_deletions", "requested_at"), []string{"list deleted accounts"}},
		"locking":          {rename("users", "email"), []string{"account "}},
		"account write":    {refuse("users", "email"), []string{"account row", "P0001"}},
		"identity read":    {rename("studio_identities", "email"), []string{"sign-in identities", "42703"}},
		"identity write":   {refuse("studio_identities", "email"), []string{"sign-in identities", "P0001"}},
		"old email write":  {refuse("studio_email_changes", "old_email"), []string{"former addresses", "P0001"}},
		"new email write":  {refuse("studio_email_changes", "new_email"), []string{"new addresses", "P0001"}},
		"audit row write":  {refuse("audit_log", "details"), []string{"audit rows", "P0001"}},
		"grant claim read": {rename("credit_grant_claims", "claim_value"), []string{"grant claims", "42703"}},
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := retentionStore(t)
			stuckAccount(t, store, "quy", 12)
			before := plainPlaces(t, store, "quy")
			c.breakIt(t, store)
			assertNamedFailure(t, store, c.want)
			// these two counts name the renamed column themselves
			if name == "listing" || name == "grant claim read" {
				return
			}
			if after := plainPlaces(t, store, "quy"); after != before {
				t.Errorf("places holding an address went from %d to %d", before, after)
			}
		})
	}
}

// assertNamedFailure sweeps a broken store: the pass fails, says every part wanted, names no address and marks
// nothing.
func assertNamedFailure(t *testing.T, store *Store, want []string) {
	t.Helper()
	report, err := stuckSweep(context.Background(), store)
	if err == nil || report.Accounts != 0 {
		t.Fatalf("report %+v, err %v: want the failure", report, err)
	}
	for _, part := range want {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not say %q", err, part)
		}
	}
	if strings.Contains(err.Error(), "@") {
		t.Errorf("error %q names an address", err)
	}
	if marked(t, store, "quy") {
		t.Error("a failed account was marked done")
	}
}

// The purge holds the account's rows while it works: a sweep that gives up waiting changes nothing.
func TestASweepThatGivesUpOnALockedAccountChangesNothing(t *testing.T) {
	store, _ := retentionStore(t)
	stuckAccount(t, store, "ray", 12)
	before := plainPlaces(t, store, "ray")
	holder, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.Exec(`SELECT 1 FROM users WHERE id = 'ray' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := stuckSweep(ctx, store); err == nil {
		t.Fatal("the sweep did not wait for the lock")
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	if after := plainPlaces(t, store, "ray"); after != before || marked(t, store, "ray") {
		t.Fatalf("places went from %d to %d, marked %v", before, after, marked(t, store, "ray"))
	}
	if report, err := stuckSweep(context.Background(), store); err != nil || report.Accounts != 1 {
		t.Fatalf("the next pass: %+v, %v", report, err)
	}
}

// The one that has been due longest is named, gone or still pending; one that is done or not due yet is not.
func TestTheAddressDueFirstIsNamed(t *testing.T) {
	store, _ := retentionStore(t)
	first := func() (time.Time, bool) {
		t.Helper()
		at, found, err := store.FirstDeletedAccountDue(t.Context(), retentionNow.AddDate(0, 0, -hashAfterDays))
		if err != nil {
			t.Fatal(err)
		}
		return at, found
	}
	stuckAccount(t, store, "young", 8)
	if at, found := first(); found {
		t.Errorf("nothing is due, and it names %v", at)
	}
	goneAccount(t, store, "gone", "gone@gone.example.com", 10)
	stuckAccount(t, store, "stuck", 12)
	if at, found := first(); !found || !at.Equal(retentionNow.AddDate(0, 0, -12)) {
		t.Errorf("named %v, %v", at, found)
	}
	if _, err := stuckSweep(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if at, found := first(); found {
		t.Errorf("all are done, and it names %v", at)
	}
}
