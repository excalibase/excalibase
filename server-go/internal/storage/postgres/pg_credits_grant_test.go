//go:build integration

package postgres

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func grant(t *testing.T, store *Store, userID string) credits.GrantResult {
	t.Helper()
	result, err := store.GrantCreditTrial(credgen.Unchecked(context.Background()), userID, trialRules(), creditsNow)
	if err != nil {
		t.Fatalf("grant %s: %v", userID, err)
	}
	return result
}

func TestTrialGrantLandsOnTheFreeOrgForNinetyDays(t *testing.T) {
	store := testStore(t)
	orgID := creditPerson(t, store, "ann")
	result := grant(t, store, "ann")
	if result.Outcome != credits.OutcomeGranted || result.OrgID != orgID {
		t.Fatalf("%+v", result)
	}
	account, _ := store.CreditAccount(credgen.Unchecked(context.Background()), orgID)
	if account.Balance != credits.FromDollars(300) || len(account.Lots) != 1 {
		t.Fatalf("%+v", account)
	}
	want := creditsNow.Add(90 * 24 * time.Hour)
	if got := account.Lots[0].ExpiresAt; got == nil || !got.Equal(want) {
		t.Fatalf("expires %v, want %v", got, want)
	}
	var kind, terms string
	if err := store.db.QueryRow(`SELECT e.kind, c.terms_version FROM credit_grant_claims c JOIN credit_entries e ON e.id = c.entry_id WHERE c.claim_kind = 'user' AND c.claim_value = 'ann'`).Scan(&kind, &terms); err != nil || kind != "grant_trial" || terms != creditsTerms {
		t.Fatalf("claim: %s %s %v", kind, terms, err)
	}
	creditInvariant(t, store, orgID)
}

func TestTenConcurrentGrantsForOnePersonGiveOneEntry(t *testing.T) {
	store := testStore(t)
	orgID := creditPerson(t, store, "bob")
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.GrantCreditTrial(credgen.Unchecked(context.Background()), "bob", trialRules(), creditsNow); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var entries int
	_ = store.db.QueryRow(`SELECT count(*) FROM credit_entries WHERE org_id = $1`, orgID).Scan(&entries)
	if entries != 1 {
		t.Fatalf("%d entries, want 1", entries)
	}
	if again := grant(t, store, "bob"); again.Outcome != credits.OutcomeAlreadyGranted {
		t.Fatalf("a replay: %+v", again)
	}
}

func TestGrantNeedsVerifiedTermsActiveAndAFreeOrg(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	creditPerson(t, store, "cat")

	if err := store.CreateUser(ctx, userNamed("dan", "dan")); err != nil {
		t.Fatal(err)
	}
	if got := grant(t, store, "dan").Outcome; got != credits.OutcomeNotEligible {
		t.Errorf("unverified: %s", got)
	}
	_ = store.MarkEmailVerified(ctx, "dan", creditsNow)
	if got := grant(t, store, "dan").Outcome; got != credits.OutcomeNeedsTerms {
		t.Errorf("terms not accepted: %s", got)
	}
	_ = store.AcceptCreditTerms(ctx, "dan", "an-old-version", creditsNow)
	if got := grant(t, store, "dan").Outcome; got != credits.OutcomeNeedsTerms {
		t.Errorf("an old terms version: %s", got)
	}
	_ = store.AcceptCreditTerms(ctx, "dan", creditsTerms, creditsNow)
	if got := grant(t, store, "dan").Outcome; got != credits.OutcomeNoFreeOrg {
		t.Errorf("no free org: %s", got)
	}

	if _, err := store.seed().Exec(`UPDATE users SET active = false WHERE id = 'cat'`); err != nil {
		t.Fatal(err)
	}
	if got := grant(t, store, "cat").Outcome; got != credits.OutcomeNotEligible {
		t.Errorf("suspended: %s", got)
	}
	_, _ = store.seed().Exec(`UPDATE users SET active = true WHERE id = 'cat'`)
	if _, err := store.seed().Exec(`INSERT INTO abuse_suspensions (user_id) VALUES ('cat')`); err != nil {
		t.Fatal(err)
	}
	if got := grant(t, store, "cat").Outcome; got != credits.OutcomeNotEligible {
		t.Errorf("abuse suspension: %s", got)
	}
}

func TestAnIdentityLinkedAfterAGrantBlocksASecondAccount(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	creditPerson(t, store, "eve")
	creditPerson(t, store, "fay")
	grant(t, store, "eve")

	if err := store.LinkStudioIdentity(ctx, "github", "gh-42", "eve", "eve@x.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := store.LinkStudioIdentity(ctx, "google", "g-7", "eve", "eve@x.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := store.LinkStudioIdentity(ctx, "github", "gh-42", "fay", "fay@x.example.com"); err == nil {
		t.Fatal("a subject already linked cannot be linked twice")
	}
	if err := store.LinkStudioIdentity(ctx, "google", "g-8", "fay", "fay@x.example.com"); err != nil {
		t.Fatal(err)
	}
	var claims int
	_ = store.db.QueryRow(`SELECT count(*) FROM credit_grant_claims WHERE user_id = 'eve'`).Scan(&claims)
	if claims != 4 {
		t.Fatalf("eve holds %d claims, want user + email + github + google", claims)
	}
}

func TestASubjectClaimedByAnotherPersonGivesNoGrantAndDoesNotBlockTheLink(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	creditPerson(t, store, "gil")
	creditPerson(t, store, "hal")
	if err := store.LinkStudioIdentity(ctx, "github", "gh-9", "gil", "gil@x.example.com"); err != nil {
		t.Fatal(err)
	}
	grant(t, store, "gil")
	if _, err := store.seed().Exec(`DELETE FROM studio_identities WHERE user_id = 'gil'`); err != nil {
		t.Fatal(err)
	}
	if err := store.LinkStudioIdentity(ctx, "github", "gh-9", "hal", "hal@x.example.com"); err != nil {
		t.Fatalf("a claimed subject must not block the link: %v", err)
	}
	if got := grant(t, store, "hal"); got.Outcome != credits.OutcomeIdentityClaimed {
		t.Fatalf("the second account got %+v", got)
	}
	var entries int
	_ = store.db.QueryRow(`SELECT count(*) FROM credit_entries WHERE org_id = 'org-hal'`).Scan(&entries)
	if entries != 0 {
		t.Fatal("a refused grant wrote an entry")
	}
	if got := grant(t, store, "hal"); got.Outcome != credits.OutcomeIdentityClaimed {
		t.Fatalf("a second attempt: %+v", got)
	}
}

func TestPendingTrialUsersAreVerifiedAcceptedAndNotYetClaimed(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	creditPerson(t, store, "p1")
	creditPerson(t, store, "p2")
	creditPerson(t, store, "p3")
	grant(t, store, "p1")
	_ = store.CreateUser(ctx, userNamed("p4", "p4"))
	pending, err := store.PendingCreditTrialUsers(ctx, creditsTerms, 10)
	if err != nil || len(pending) != 2 || pending[0] != "p2" || pending[1] != "p3" {
		t.Fatalf("%v %v", pending, err)
	}
}

func TestADeletedAccountsAddressCannotEarnASecondGrant(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	creditPerson(t, store, "h1")
	grant(t, store, "h1")
	for _, statement := range []string{`DELETE FROM org_members WHERE user_id = 'h1'`, `DELETE FROM orgs WHERE id = 'org-h1'`, `DELETE FROM users WHERE id = 'h1'`} {
		if _, err := store.seed().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	// The same address signs up again as a new account.
	if err := store.CreateUser(ctx, &domain.User{ID: "h2", Username: "h2", Email: "H1@x.example.com", PasswordHash: "x", Role: "user", Active: true}); err != nil {
		t.Fatal(err)
	}
	_ = store.MarkEmailVerified(ctx, "h2", creditsNow)
	if err := store.CreateOrgWithOwner(ctx, ownedOrg("org-h2", "org-h2", "h2", domain.Free), 1); err != nil {
		t.Fatal(err)
	}
	_ = store.AcceptCreditTerms(ctx, "h2", creditsTerms, creditsNow)
	if got := grant(t, store, "h2").Outcome; got != credits.OutcomeIdentityClaimed {
		t.Fatalf("the same address twice: %s", got)
	}
}

// A link that starts while a grant is deciding waits for it, so its claim is never missed.
func TestLinkingAnIdentityWaitsForARunningGrant(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	creditPerson(t, store, "i1")
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, creditGrantLockSpace); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- store.LinkStudioIdentity(ctx, "github", "gh-race", "i1", "i1@x.example.com") }()
	select {
	case err := <-done:
		t.Fatalf("the link did not wait for the grant lock: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func replaceID(statement, id string) string {
	return strings.NewReplacer("w2", id, "org-w2", "org-"+id).Replace(statement)
}

func TestTheAcceptedTermsVersionIsReadBackAndEmptyForSomeoneWhoNeverAccepted(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	if version, err := store.CreditTermsVersion(ctx, "nobody"); err != nil || version != "" {
		t.Fatalf("never accepted: %q %v", version, err)
	}
	if err := store.AcceptCreditTerms(ctx, "reader", "terms-7", creditsNow); err != nil {
		t.Fatal(err)
	}
	if version, err := store.CreditTermsVersion(ctx, "reader"); err != nil || version != "terms-7" {
		t.Fatalf("%q %v", version, err)
	}
	if err := store.AcceptCreditTerms(ctx, "reader", "terms-8", creditsNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if version, _ := store.CreditTermsVersion(ctx, "reader"); version != "terms-8" {
		t.Fatalf("a later acceptance replaces the earlier one: %q", version)
	}
}

// The state must agree with the sweep: whoever the sweep would not grant is blocked.
func TestTheTrialStateIsBlockedForWhoeverTheSweepPassesOver(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	for id, change := range map[string]string{
		"ready":      "",
		"unverified": `UPDATE users SET email_verified_at = NULL WHERE id = 'unverified'`,
		"inactive":   `UPDATE users SET active = false WHERE id = 'inactive'`,
		"paid":       `UPDATE orgs SET tier = 'PRO' WHERE id = 'org-paid'`,
	} {
		creditPerson(t, store, id)
		if change == "" {
			continue
		}
		if _, err := store.seed().Exec(change); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := store.PendingCreditTrialUsers(ctx, creditsTerms, 10)
	if err != nil || len(pending) != 1 || pending[0] != "ready" {
		t.Fatalf("pending %v %v", pending, err)
	}
	for id, blocked := range map[string]bool{"ready": false, "unverified": true, "inactive": true, "paid": true} {
		state, err := store.CreditTrialState(ctx, id)
		if err != nil || state.State != "none" || state.Blocked != blocked {
			t.Errorf("%s: %+v %v, want blocked %v", id, state, err, blocked)
		}
	}
	grant(t, store, "ready")
	if state, err := store.CreditTrialState(ctx, "ready"); err != nil || state.State != "granted" || state.Blocked {
		t.Errorf("granted: %+v %v", state, err)
	}
}
