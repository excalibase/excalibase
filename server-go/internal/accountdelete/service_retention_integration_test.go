//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

const (
	aliceAddress = alice + "@example.test"
	aliceOld     = "before-" + alice + "@example.test"
	// backdateSQL moves a pending deletion's request (and the due date with it) the given number of days back.
	backdateSQL = `UPDATE account_deletions SET requested_at = now() - make_interval(days => $2), due_at = now() - make_interval(days => $2) WHERE user_id = $1`
)

type retentionWorld struct {
	*serviceWorld
	hasher *emailhash.Hasher
	mails  *addressMail
}

// addressMail records every address a deletion notice would go to.
type addressMail struct {
	tokenMail
	deleted []string
	stuck   []string
}

func (m *addressMail) AccountDeleted(_ context.Context, address string) {
	m.deleted = append(m.deleted, address)
}

func (m *addressMail) DeletionStuck(_ context.Context, address string, _ accountdelete.StuckNotice) error {
	m.stuck = append(m.stuck, address)
	return nil
}

// newStuckWorld is alice's delete-now whose project cannot be torn down, with her address in every place a
// pending account keeps it.
func newStuckWorld(t *testing.T) *retentionWorld {
	t.Helper()
	sw := newServiceWorld(t, projOne)
	// built at run time: a literal 32-character key trips the repo's secret scan
	hasher, err := emailhash.New(strings.Repeat("cd", emailhash.MinKeyLen/2))
	if err != nil {
		t.Fatal(err)
	}
	sw.pg.SetEmailHasher(hasher)
	mails := &addressMail{}
	sw.svc = accountdelete.NewService(accountdelete.Deps{Store: sw.store, Projects: sw.projects, Notifier: mails,
		Auditor: accountdelete.NewAuditLog(sw.pg), Stuck: sw.store, StuckMail: mails})
	sw.svc.SetBackground(func(work func()) { work() })
	sw.projects.onDeleteNow = func(string) error { return errors.New("teardown failed") }
	world := &retentionWorld{serviceWorld: sw, hasher: hasher, mails: mails}
	world.request(t, alice)
	sw.exec(`INSERT INTO studio_identities (provider, subject, user_id, email) VALUES ('github', 'sub-alice', $1, $2)`, alice, aliceAddress)
	sw.exec(`INSERT INTO studio_email_changes (user_id, old_email, new_email, token_hash, expires_at) VALUES ($1, $2, $3, 'change-alice', now())`, alice, aliceOld, aliceAddress)
	sw.exec(`INSERT INTO credit_grant_claims (claim_kind, claim_value, user_id, org_id) VALUES ('email', $2, $1, $3)`, alice, aliceAddress, orgSolo)
	sw.exec(`INSERT INTO ssh_tunnel_sessions (id, key_id, key_fingerprint, user_id, user_email_copy, project_id, engine, port, client_ip) VALUES ('s-alice', 'k', 'fp', $1, $2, $3, 'postgres', 5432, '192.0.2.1')`, alice, aliceAddress, projOne)
	return world
}

func (w *retentionWorld) request(t *testing.T, userID string) {
	t.Helper()
	if _, err := w.svc.Request(context.Background(), userID, true); err != nil {
		t.Fatal(err)
	}
}

// readable counts the places that still hold the address in the clear.
func (w *retentionWorld) readable(address string) int {
	w.t.Helper()
	return w.count(`SELECT
		(SELECT count(*) FROM users WHERE email ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM audit_log WHERE details ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM studio_identities WHERE email ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM studio_email_changes WHERE old_email ILIKE '%' || $1 || '%' OR new_email ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM credit_grant_claims WHERE claim_value ILIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM ssh_tunnel_sessions WHERE user_email_copy ILIKE '%' || $1 || '%')`, address)
}

// sweep is one retention pass as the server runs it: everything asked 20 days ago or longer.
func (w *retentionWorld) sweep() postgres.EmailRetentionReport {
	w.t.Helper()
	report, err := w.pg.SweepDeletedAccountEmails(context.Background(), time.Now().AddDate(0, 0, -20), 50)
	if err != nil {
		w.t.Fatalf("sweep: %v", err)
	}
	return report
}

func (w *retentionWorld) emailOf(userID string) string {
	w.t.Helper()
	var address string
	if err := w.db.QueryRow(`SELECT email FROM users WHERE id = $1`, userID).Scan(&address); err != nil {
		w.t.Fatalf("email of %s: %v", userID, err)
	}
	return address
}

func TestRetention_AStuckAccountIsHashed20DaysAfterItsRequest(t *testing.T) {
	w := newStuckWorld(t)
	w.exec(backdateSQL, alice, 21)
	w.exec(`INSERT INTO audit_log (user_id, action, resource, resource_id, details) VALUES ($1, 'studio_account.email_change', 'user', $1, $2)`,
		alice, `{"oldEmail":"`+aliceOld+`","newEmail":"`+aliceAddress+`"}`)

	if report := w.sweep(); report.Accounts != 1 {
		t.Fatalf("report %+v, want the stuck account", report)
	}
	for _, address := range []string{aliceAddress, aliceOld} {
		if n := w.readable(address); n != 0 {
			t.Fatalf("%d places still hold %s", n, address)
		}
	}
	if got := w.emailOf(alice); got != w.hasher.Hash(aliceAddress) {
		t.Fatalf("users.email %q, want the digest", got)
	}
	if w.status(projOne) == "" || w.count(`SELECT count(*) FROM account_deletions WHERE user_id = $1 AND status = 'pending'`, alice) != 1 {
		t.Fatal("hashing must leave the project and the pending deletion as they are")
	}
	if again := w.sweep(); again.Accounts != 0 {
		t.Fatalf("a second pass did %+v", again)
	}
}

func TestRetention_AStuckAccountAsked19DaysAgoIsUntouched(t *testing.T) {
	w := newStuckWorld(t)
	w.exec(backdateSQL, alice, 19)
	before := w.readable(aliceAddress)
	if report := w.sweep(); report.Accounts != 0 {
		t.Fatalf("report %+v, want nothing", report)
	}
	if after := w.readable(aliceAddress); after != before || w.emailOf(alice) != aliceAddress {
		t.Fatalf("places holding the address went from %d to %d", before, after)
	}
}

// A deletion that was cancelled and left restoring is not a request any more.
func TestRetention_ARestoringAccountKeepsItsAddress(t *testing.T) {
	w := newStuckWorld(t)
	w.exec(backdateSQL, alice, 21)
	w.exec(`UPDATE account_deletions SET status = 'restoring' WHERE user_id = $1`, alice)
	if report := w.sweep(); report.Accounts != 0 || w.emailOf(alice) != aliceAddress {
		t.Fatalf("report %+v, email %q: a restored account was hashed", report, w.emailOf(alice))
	}
}

// The purge of a hashed account finds only the digest: nothing plain comes back and nothing is mailed to it.
func TestRetention_APurgeAfterTheHashingWritesAndMailsNoAddress(t *testing.T) {
	w := newStuckWorld(t)
	w.exec(backdateSQL, alice, 21)
	w.sweep()
	w.projects.onDeleteNow = nil
	w.svc.RunDue(context.Background())
	if !w.accountGone() {
		t.Fatal("the deletion did not finish")
	}
	if n := w.readable(aliceAddress); n != 0 {
		t.Fatalf("%d places hold the address after the purge", n)
	}
	if len(w.mails.deleted) != 0 {
		t.Fatalf("mailed %v, want nothing sent to a digest", w.mails.deleted)
	}
}

func TestRetention_AHashedStuckAccountIsNotMailedTheStuckNotice(t *testing.T) {
	w := newStuckWorld(t)
	w.exec(backdateSQL, alice, 21)
	w.sweep()
	w.svc.RunDue(context.Background())
	if len(w.mails.stuck) != 0 {
		t.Fatalf("mailed %v, want nothing sent to a digest", w.mails.stuck)
	}
}

// purged removes alice's account as the sweep of deletions does, and backdates what it left to the given ages.
func (w *retentionWorld) purged(requestedDaysAgo, deletedDaysAgo int) {
	w.t.Helper()
	w.projects.onDeleteNow = nil
	w.svc.RunDue(context.Background())
	if !w.accountGone() {
		w.t.Fatal("the deletion did not finish")
	}
	for action, days := range map[string]int{accountdelete.AuditRequested: requestedDaysAgo, accountdelete.AuditDeleted: deletedDaysAgo} {
		w.exec(`UPDATE audit_log SET timestamp = now() - make_interval(days => $3) WHERE action = $1 AND resource_id = $2`, action, alice, days)
	}
}

func TestRetention_APurgedAccountCounts20DaysFromTheRequestNotThePurge(t *testing.T) {
	w := newStuckWorld(t)
	w.purged(21, 1)
	if report := w.sweep(); report.Accounts != 1 {
		t.Fatalf("report %+v, want the account asked 21 days ago", report)
	}
	if n := w.readable(aliceAddress); n != 0 {
		t.Fatalf("%d places still hold the address", n)
	}
}

// An earlier request that was cancelled does not start the clock of the one that deleted the account.
func TestRetention_ACancelledEarlierRequestDoesNotStartTheClock(t *testing.T) {
	w := newStuckWorld(t)
	w.purged(8, 1)
	w.exec(`INSERT INTO audit_log (user_id, action, resource, resource_id, details, timestamp) VALUES ($1, $2, 'user', $1, '{}', now() - interval '90 days')`,
		alice, accountdelete.AuditRequested)
	if report := w.sweep(); report.Accounts != 0 {
		t.Fatalf("report %+v, want nothing: asked 8 days ago", report)
	}
}

// The address is free once hashed, so a second account can be asked away and reach day 20 with the same one.
func TestRetention_TwoStuckAccountsOfOneAddressAreBothHashed(t *testing.T) {
	w := newStuckWorld(t)
	w.exec(backdateSQL, alice, 21)
	w.sweep()
	w.user(bob, "user")
	w.exec(`UPDATE users SET email = $2 WHERE id = $1`, bob, strings.ToUpper(aliceAddress))
	w.org("org-bob", bob, nil)
	w.project("proj-bob", "org-bob")
	w.projects.onDeleteNow = func(string) error { return errors.New("teardown failed") }
	w.request(t, bob)
	w.exec(backdateSQL, bob, 21)
	if report := w.sweep(); report.Accounts != 1 {
		t.Fatalf("report %+v, want bob's account", report)
	}
	digest := w.hasher.Hash(aliceAddress)
	if got := w.emailOf(bob); got != digest+":"+bob {
		t.Fatalf("users.email %q, want the digest kept apart by the account id", got)
	}
}

// A purge that holds the account while the sweep reaches it wins; the next pass reads what it left.
func TestRetention_ThePurgeAndTheSweepDoNotOverlap(t *testing.T) {
	w := newStuckWorld(t)
	w.exec(backdateSQL, alice, 21)
	tx, err := w.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT 1 FROM account_deletions d JOIN users u ON u.id = d.user_id WHERE d.user_id = $1 FOR UPDATE`, alice); err != nil {
		t.Fatal(err)
	}
	done := make(chan postgres.EmailRetentionReport, 1)
	go func() {
		report, err := w.pg.SweepDeletedAccountEmails(context.Background(), time.Now().AddDate(0, 0, -20), 50)
		if err != nil {
			t.Errorf("sweep: %v", err)
		}
		done <- report
	}()
	select {
	case report := <-done:
		t.Fatalf("the sweep did %+v while the purge held the account", report)
	case <-time.After(time.Second):
	}
	if _, err := tx.Exec(`DELETE FROM account_deletions WHERE user_id = $1`, alice); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if report := <-done; report.Accounts != 0 {
		t.Fatalf("report %+v, want the gone account left for the next pass", report)
	}
	if w.count(`SELECT count(*) FROM account_email_retention WHERE user_id = $1`, alice) != 0 {
		t.Fatal("the account was marked done before the purge's own rows could be read")
	}
}
