//go:build integration

package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

func hasCreditAccount(t *testing.T, store *Store, orgID string) bool {
	t.Helper()
	var exists bool
	if err := store.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM credit_accounts WHERE org_id = $1)`, orgID).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

// requireNoCredit holds an org to what an org that was never given credit looks like to every reader.
func requireNoCredit(t *testing.T, store *Store, orgID string) {
	t.Helper()
	ctx := context.Background()
	if hasCreditAccount(t, store, orgID) {
		t.Errorf("%s holds a credit account", orgID)
	}
	usedUp, err := planbudget.CreditUsedUp(ctx, store.db, orgID)
	if err != nil || usedUp {
		t.Errorf("%s: credit used up = %v, %v; want false", orgID, usedUp, err)
	}
	metered, err := store.SampledOrgs(ctx)
	if err != nil || slices.Contains(metered, orgID) {
		t.Errorf("%s is metered: %v %v", orgID, metered, err)
	}
	orgs, err := NewCreditZeroStore(store).Orgs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, org := range orgs {
		if org.OrgID == orgID {
			t.Errorf("%s is under the $0 rules: %+v", orgID, org)
		}
	}
}

func TestAPendingGrantLeavesTheOrgAsOneWithNoCreditAccount(t *testing.T) {
	store := testStore(t)
	store.SetPlanBudget(zeroGate())
	waiting := bulkPerson(t, store, "ann", false)
	control := bulkPerson(t, store, "bob", false)
	outcome, err := store.BulkGrantOrg(context.Background(), bulkGrant(waiting), creditsTerms, creditsNow)
	if err != nil || outcome != credits.BulkPending {
		t.Fatalf("outcome = %v, %v", outcome, err)
	}
	requireNoCredit(t, store, waiting)
	requireNoCredit(t, store, control)
	// The free allowance fits two such databases; a third is admitted only while the org is not held at $0.
	for _, org := range []string{control, waiting} {
		for _, suffix := range []string{"-a", "-b", "-c"} {
			if err := store.Create(instanceRow("proj-"+org+suffix, org)); err != nil {
				t.Errorf("%s database %s: %v", org, suffix, err)
			}
		}
	}
}

func TestAGrantThatReachesNobodyOpensNoAccount(t *testing.T) {
	store := testStore(t)
	orgID := bulkPerson(t, store, "ann", false)
	mustExec(t, store, `UPDATE users SET active = FALSE WHERE id = 'ann'`)
	outcome, err := store.BulkGrantOrg(context.Background(), bulkGrant(orgID), creditsTerms, creditsNow)
	if err != nil || outcome != credits.BulkIneligible {
		t.Fatalf("outcome = %v, %v", outcome, err)
	}
	requireNoCredit(t, store, orgID)
}

func TestAcceptingTheTermsOpensNoAccountWhereNothingLands(t *testing.T) {
	store := testStore(t)
	nothingWaiting := bulkPerson(t, store, "ann", true)
	suspended := bulkPerson(t, store, "bob", false)
	if _, err := store.BulkGrantOrg(context.Background(), bulkGrant(suspended), creditsTerms, creditsNow); err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptCreditTerms(context.Background(), "bob", creditsTerms, creditsNow); err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ('bob', 'bob@x.example.com', 'proxy')`)
	for _, person := range []string{"ann", "bob"} {
		if n, err := store.ApplyPendingBulkGrants(context.Background(), person, creditsTerms, creditsNow); err != nil || n != 0 {
			t.Fatalf("%s: applied %d, %v", person, n, err)
		}
	}
	requireNoCredit(t, store, nothingWaiting)
	if hasCreditAccount(t, store, suspended) {
		t.Error("a grant still waiting on a suspended owner opened an account")
	}
}

// The run has read "not accepted" but not committed when the owner accepts: the acceptance must still find
// the grant. A trigger holds the run open at that point.
func TestAnAcceptanceDuringACampaignRunStillLandsTheGrant(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	orgID := bulkPerson(t, store, "ann", false)
	mustExec(t, store, `CREATE FUNCTION slow_pending_grant() RETURNS trigger AS $$ BEGIN PERFORM pg_sleep(2); RETURN NEW; END $$ LANGUAGE plpgsql`)
	mustExec(t, store, `CREATE TRIGGER slow_pending_grant AFTER INSERT ON credit_bulk_grants FOR EACH ROW EXECUTE FUNCTION slow_pending_grant()`)
	ran := make(chan error, 1)
	go func() {
		_, err := store.BulkGrantOrg(context.Background(), bulkGrant(orgID), creditsTerms, creditsNow)
		ran <- err
	}()
	waitForSleepingBackend(t, store)
	if err := store.AcceptCreditTerms(context.Background(), "ann", creditsTerms, creditsNow); err != nil {
		t.Fatal(err)
	}
	applied, err := store.ApplyPendingBulkGrants(context.Background(), "ann", creditsTerms, creditsNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if applied != 1 || balanceOf(t, store, orgID) != bulkAmount {
		t.Fatalf("applied %d, balance %d: the grant is stuck pending", applied, balanceOf(t, store, orgID))
	}
	creditInvariant(t, store, orgID)
}

func waitForSleepingBackend(t *testing.T, store *Store) {
	t.Helper()
	for range 200 {
		var sleeping bool
		if err := store.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event = 'PgSleep')`).Scan(&sleeping); err != nil {
			t.Fatal(err)
		}
		if sleeping {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the campaign run never reached its insert")
}

// An install that ran a campaign before holds empty accounts already. Migration 208 removes the ones that were
// never given credit, and only those.
func TestTheMigrationRemovesOnlyAccountsThatWereNeverGivenCredit(t *testing.T) {
	store := testStore(t)
	store.SetPlanBudget(zeroGate())
	ctx := context.Background()
	empty := bulkPerson(t, store, "ann", false)
	billedNothing := bulkPerson(t, store, "bob", false)
	spent := creditPerson(t, store, "cat")
	funded := creditPerson(t, store, "dan")
	for _, org := range []string{empty, billedNothing} {
		mustExec(t, store, `INSERT INTO credit_accounts (org_id) VALUES ($1)`, org)
		mustExec(t, store, `INSERT INTO credit_meter_watermarks (org_id, watermark) VALUES ($1, now())`, org)
	}
	mustExec(t, store, `INSERT INTO credit_entries (org_id, kind, amount_micros, idempotency_key, actor) VALUES ($1, 'usage', 0, 'usage:bob:1', 'system')`, billedNothing)
	fund(t, store, spent, 5)
	drain(t, store, spent)
	fund(t, store, funded, 5)
	mustExec(t, store, `INSERT INTO credit_meter_watermarks (org_id, watermark) VALUES ($1, now())`, spent)

	body, err := migrationsFS.ReadFile("migrations/000208_credit_accounts_never_funded.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, string(body))

	for _, org := range []string{empty, billedNothing} {
		requireNoCredit(t, store, org)
		if _, marked, err := store.CreditMeterWatermark(ctx, org); err != nil || marked {
			t.Errorf("%s keeps a meter watermark: %v %v", org, marked, err)
		}
	}
	for _, org := range []string{spent, funded} {
		if !hasCreditAccount(t, store, org) {
			t.Errorf("%s was given credit and lost its account", org)
		}
	}
	if _, marked, err := store.CreditMeterWatermark(ctx, spent); err != nil || !marked {
		t.Errorf("%s lost its meter watermark: %v %v", spent, marked, err)
	}
	if usedUp, err := planbudget.CreditUsedUp(ctx, store.db, spent); err != nil || !usedUp {
		t.Errorf("%s spent its credit and must stay used up: %v %v", spent, usedUp, err)
	}
}
