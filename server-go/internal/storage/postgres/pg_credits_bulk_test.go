//go:build integration

package postgres

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const bulkCampaign = "dec-2026-goodwill"

var bulkAmount = credits.FromDollars(100)

// bulkPerson seeds a verified account that owns one free org; acceptTerms says whether it accepted the credit terms.
func bulkPerson(t *testing.T, store *Store, id string, acceptTerms bool) string {
	t.Helper()
	ctx := context.Background()
	if err := store.CreateUser(ctx, userNamed(id, id)); err != nil {
		t.Fatalf("seed user %s: %v", id, err)
	}
	if err := store.MarkEmailVerified(ctx, id, creditsNow); err != nil {
		t.Fatalf("verify %s: %v", id, err)
	}
	orgID := "org-" + id
	if err := store.CreateOrgWithOwner(ctx, ownedOrg(orgID, orgID, id, domain.Free), 1); err != nil {
		t.Fatalf("seed org %s: %v", id, err)
	}
	if acceptTerms {
		if err := store.AcceptCreditTerms(ctx, id, creditsTerms, creditsNow); err != nil {
			t.Fatalf("accept terms %s: %v", id, err)
		}
	}
	return orgID
}

func bulkGrant(orgID string) credits.BulkGrant {
	return credits.BulkGrant{Campaign: bulkCampaign, OrgID: orgID, Amount: bulkAmount, Reason: "December goodwill credit", Actor: "admin-1"}
}

func bulkCutoff() credits.BulkFilter {
	return credits.BulkFilter{CreatedBefore: time.Now().Add(time.Hour)}
}

func balanceOf(t *testing.T, store *Store, orgID string) credits.Micros {
	t.Helper()
	account, err := store.CreditAccount(context.Background(), orgID)
	if err != nil {
		t.Fatal(err)
	}
	return account.Balance
}

func bulkStatus(t *testing.T, store *Store, orgID string) string {
	t.Helper()
	var status string
	if err := store.db.QueryRow(`SELECT status FROM credit_bulk_grants WHERE campaign = $1 AND org_id = $2`, bulkCampaign, orgID).Scan(&status); err != nil {
		t.Fatalf("status of %s: %v", orgID, err)
	}
	return status
}

func TestBulkAudienceKeepsOnlyActiveVerifiedUnsuspendedHumans(t *testing.T) {
	store := testStore(t)
	for _, id := range []string{"good", "inactive", "unverified", "suspended", "robot", "late"} {
		bulkPerson(t, store, id, false)
	}
	mustExec(t, store, `UPDATE users SET active = FALSE WHERE id = 'inactive'`)
	mustExec(t, store, `UPDATE users SET email_verified_at = NULL WHERE id = 'unverified'`)
	mustExec(t, store, `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ('suspended', 'suspended@x.example.com', 'proxy')`)
	mustExec(t, store, `UPDATE users SET kind = 'service' WHERE id = 'robot'`)
	mustExec(t, store, `UPDATE users SET created_at = now() + interval '2 hours' WHERE id = 'late'`)
	audience, err := store.BulkAudience(context.Background(), bulkCutoff(), bulkCampaign, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if audience.Count != 1 || len(audience.Rows) != 1 {
		t.Fatalf("audience = %+v, want only the good account", audience)
	}
	if row := audience.Rows[0]; row.OrgID != "org-good" || row.OwnerID != "good" || row.OwnerEmail != "good@x.example.com" {
		t.Fatalf("row = %+v", row)
	}
}

func TestBulkAudienceCanLeaveOutOrgsThatHoldTheCampaign(t *testing.T) {
	store := testStore(t)
	bulkPerson(t, store, "ann", true)
	bulkPerson(t, store, "bob", true)
	if _, err := store.BulkGrantOrg(context.Background(), bulkGrant("org-ann"), creditsTerms, creditsNow); err != nil {
		t.Fatal(err)
	}
	filter := bulkCutoff()
	all, _ := store.BulkAudience(context.Background(), filter, bulkCampaign, "", 100)
	filter.ExcludeGranted = true
	left, err := store.BulkAudience(context.Background(), filter, bulkCampaign, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if all.Count != 2 || left.Count != 1 || left.Rows[0].OrgID != "org-bob" {
		t.Fatalf("all %d, left %+v", all.Count, left)
	}
}

func TestBulkAudiencePagesByOrgID(t *testing.T) {
	store := testStore(t)
	for i := 0; i < 5; i++ {
		bulkPerson(t, store, fmt.Sprintf("p%d", i), false)
	}
	page, err := store.BulkAudience(context.Background(), bulkCutoff(), bulkCampaign, "org-p1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 2 || page.Rows[0].OrgID != "org-p2" || page.Rows[1].OrgID != "org-p3" {
		t.Fatalf("page = %+v", page)
	}
}

func TestBulkGrantAfterAcceptanceLandsAtOnceAndOnlyOnce(t *testing.T) {
	store := testStore(t)
	orgID := bulkPerson(t, store, "ann", true)
	first, err := store.BulkGrantOrg(context.Background(), bulkGrant(orgID), creditsTerms, creditsNow)
	if err != nil || first != credits.BulkApplied {
		t.Fatalf("first = %v, %v", first, err)
	}
	again, err := store.BulkGrantOrg(context.Background(), bulkGrant(orgID), creditsTerms, creditsNow)
	if err != nil || again != credits.BulkAlready {
		t.Fatalf("again = %v, %v", again, err)
	}
	if got := balanceOf(t, store, orgID); got != bulkAmount {
		t.Fatalf("balance = %d, want %d", got, bulkAmount)
	}
	creditInvariant(t, store, orgID)
	var kind, key string
	if err := store.db.QueryRow(`SELECT e.kind, e.idempotency_key FROM credit_entries e WHERE e.org_id = $1`, orgID).Scan(&kind, &key); err != nil || kind != "grant_admin" {
		t.Fatalf("entry kind %q key %q err %v", kind, key, err)
	}
	if status := bulkStatus(t, store, orgID); status != "applied" {
		t.Fatalf("status = %s", status)
	}
}

func TestBulkGrantBeforeAcceptanceIsPendingAndAppliesOnceOnAcceptance(t *testing.T) {
	store := testStore(t)
	orgID := bulkPerson(t, store, "ann", false)
	outcome, err := store.BulkGrantOrg(context.Background(), bulkGrant(orgID), creditsTerms, creditsNow)
	if err != nil || outcome != credits.BulkPending {
		t.Fatalf("outcome = %v, %v", outcome, err)
	}
	if got := balanceOf(t, store, orgID); got != 0 {
		t.Fatalf("a pending grant must not touch the balance, got %d", got)
	}
	if n, err := store.ApplyPendingBulkGrants(context.Background(), "ann", creditsTerms, creditsNow); err != nil || n != 0 {
		t.Fatalf("applying without acceptance: n=%d err=%v", n, err)
	}
	if got := balanceOf(t, store, orgID); got != 0 || bulkStatus(t, store, orgID) != "pending" {
		t.Fatal("no acceptance, so the grant must stay pending")
	}
	if err := store.AcceptCreditTerms(context.Background(), "ann", creditsTerms, creditsNow); err != nil {
		t.Fatal(err)
	}
	if n, err := store.ApplyPendingBulkGrants(context.Background(), "ann", creditsTerms, creditsNow); err != nil || n != 1 {
		t.Fatalf("on acceptance: n=%d err=%v", n, err)
	}
	if n, err := store.ApplyPendingBulkGrants(context.Background(), "ann", creditsTerms, creditsNow); err != nil || n != 0 {
		t.Fatalf("a second acceptance must apply nothing: n=%d err=%v", n, err)
	}
	if got := balanceOf(t, store, orgID); got != bulkAmount {
		t.Fatalf("balance = %d, want %d once", got, bulkAmount)
	}
	creditInvariant(t, store, orgID)
	if status := bulkStatus(t, store, orgID); status != "applied" {
		t.Fatalf("status = %s", status)
	}
}

func TestPendingGrantsOfTwoCampaignsEachApplyOnce(t *testing.T) {
	store := testStore(t)
	orgID := bulkPerson(t, store, "ann", false)
	for _, campaign := range []string{"camp-one", "camp-two"} {
		grant := bulkGrant(orgID)
		grant.Campaign = campaign
		if _, err := store.BulkGrantOrg(context.Background(), grant, creditsTerms, creditsNow); err != nil {
			t.Fatal(err)
		}
	}
	_ = store.AcceptCreditTerms(context.Background(), "ann", creditsTerms, creditsNow)
	n, err := store.ApplyPendingBulkGrants(context.Background(), "ann", creditsTerms, creditsNow)
	if err != nil || n != 2 || balanceOf(t, store, orgID) != 2*bulkAmount {
		t.Fatalf("n=%d err=%v balance=%d", n, err, balanceOf(t, store, orgID))
	}
}

func TestTenAcceptancesApplyAPendingGrantOnce(t *testing.T) {
	store := testStore(t)
	orgID := bulkPerson(t, store, "ann", false)
	if _, err := store.BulkGrantOrg(context.Background(), bulkGrant(orgID), creditsTerms, creditsNow); err != nil {
		t.Fatal(err)
	}
	_ = store.AcceptCreditTerms(context.Background(), "ann", creditsTerms, creditsNow)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.ApplyPendingBulkGrants(context.Background(), "ann", creditsTerms, creditsNow); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := balanceOf(t, store, orgID); got != bulkAmount {
		t.Fatalf("balance = %d, want %d", got, bulkAmount)
	}
	creditInvariant(t, store, orgID)
}

func TestTenRunsOfOneCampaignGrantAnOrgOnce(t *testing.T) {
	store := testStore(t)
	orgID := bulkPerson(t, store, "ann", true)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.BulkGrantOrg(context.Background(), bulkGrant(orgID), creditsTerms, creditsNow); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := balanceOf(t, store, orgID); got != bulkAmount {
		t.Fatalf("balance = %d, want %d", got, bulkAmount)
	}
	creditInvariant(t, store, orgID)
}

// A grant racing the owner's acceptance must end applied once, whichever commits first.
func TestAGrantRacingAcceptanceIsNeverStuckOrDoubled(t *testing.T) {
	store := testStore(t)
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("racer%d", i)
		orgID := bulkPerson(t, store, id, false)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := store.BulkGrantOrg(context.Background(), bulkGrant(orgID), creditsTerms, creditsNow); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := store.AcceptCreditTerms(context.Background(), id, creditsTerms, creditsNow); err != nil {
				t.Error(err)
				return
			}
			if _, err := store.ApplyPendingBulkGrants(context.Background(), id, creditsTerms, creditsNow); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		if got := balanceOf(t, store, orgID); got != bulkAmount {
			t.Fatalf("%s: balance = %d, want %d (stuck pending or doubled)", id, got, bulkAmount)
		}
	}
}

func TestPendingGrantWaitsForASuspendedOwnerAndIsRefusedToTheIneligible(t *testing.T) {
	store := testStore(t)
	orgID := bulkPerson(t, store, "ann", false)
	if _, err := store.BulkGrantOrg(context.Background(), bulkGrant(orgID), creditsTerms, creditsNow); err != nil {
		t.Fatal(err)
	}
	_ = store.AcceptCreditTerms(context.Background(), "ann", creditsTerms, creditsNow)
	mustExec(t, store, `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ('ann', 'ann@x.example.com', 'proxy')`)
	if n, err := store.ApplyPendingBulkGrants(context.Background(), "ann", creditsTerms, creditsNow); err != nil || n != 0 {
		t.Fatalf("a suspended owner: n=%d err=%v", n, err)
	}
	other := bulkPerson(t, store, "zed", true)
	mustExec(t, store, `UPDATE users SET active = FALSE WHERE id = 'zed'`)
	if outcome, err := store.BulkGrantOrg(context.Background(), bulkGrant(other), creditsTerms, creditsNow); err != nil || outcome != credits.BulkIneligible {
		t.Fatalf("an inactive owner: %v %v", outcome, err)
	}
	if balanceOf(t, store, other) != 0 {
		t.Fatal("an inactive account was paid")
	}
}

func TestBulkGrantsTableRefusesTheSameOrgTwiceInACampaign(t *testing.T) {
	store := testStore(t)
	orgID := bulkPerson(t, store, "ann", false)
	insert := `INSERT INTO credit_bulk_grants (campaign, org_id, user_id, amount_micros, status) VALUES ('c-1', $1, 'ann', 1, 'pending')`
	if _, err := store.db.Exec(insert, orgID); err != nil {
		t.Fatal(err)
	}
	_, err := store.db.Exec(insert, orgID)
	var pqErr *pq.Error
	if !asPQ(err, &pqErr) || pqErr.Code.Name() != "unique_violation" {
		t.Fatalf("want a unique violation, got %v", err)
	}
}

func asPQ(err error, target **pq.Error) bool {
	pqErr, ok := err.(*pq.Error)
	*target = pqErr
	return ok
}

func TestBulkCampaignStartsOnceWithOneAuditRowAndListsTotals(t *testing.T) {
	store := testStore(t)
	applied := bulkPerson(t, store, "ann", true)
	pending := bulkPerson(t, store, "bob", false)
	campaign := credits.BulkCampaign{Campaign: bulkCampaign, AmountMicros: bulkAmount, Reason: "December goodwill credit", CreatedBy: "admin-1", Filter: bulkCutoff()}
	audit := credits.AuditRecord{UserID: "admin-1", Action: "admin.credit_bulk_grant", Resource: "credit_campaign", ResourceID: bulkCampaign, Details: "d"}
	_, created, err := store.BulkStartCampaign(context.Background(), campaign, audit, creditsNow)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	stored, created, err := store.BulkStartCampaign(context.Background(), campaign, audit, creditsNow)
	if err != nil || created || stored.AmountMicros != bulkAmount || stored.Reason != campaign.Reason {
		t.Fatalf("second start: %+v created=%v err=%v", stored, created, err)
	}
	var audits int
	_ = store.db.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'admin.credit_bulk_grant' AND resource_id = $1`, bulkCampaign).Scan(&audits)
	if audits != 1 {
		t.Fatalf("audit rows = %d, want 1", audits)
	}
	for _, org := range []string{applied, pending} {
		if _, err := store.BulkGrantOrg(context.Background(), bulkGrant(org), creditsTerms, creditsNow); err != nil {
			t.Fatal(err)
		}
	}
	list, err := store.BulkCampaigns(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	got := list[0]
	if got.Orgs != 2 || got.Applied != 1 || got.Pending != 1 || got.AppliedMicros != bulkAmount || got.PendingMicros != bulkAmount || got.Filter.CreatedBefore.IsZero() {
		t.Fatalf("totals = %+v", got)
	}
}

// The whole run through the service: preview, run, rerun, and the ledger adds up.
func TestBulkCampaignThroughTheServiceIsIdempotentAndTheLedgerAddsUp(t *testing.T) {
	store := testStore(t)
	accepted := bulkPerson(t, store, "ann", true)
	waiting := bulkPerson(t, store, "bob", false)
	bulkPerson(t, store, "cat", true)
	mustExec(t, store, `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ('cat', 'cat@x.example.com', 'proxy')`)
	service := credits.NewService(store, trialRules(), nil)
	preview, err := service.BulkPreview(context.Background(), bulkCutoff(), bulkCampaign)
	if err != nil || preview.Count != 2 {
		t.Fatalf("preview = %+v err=%v", preview, err)
	}
	request := credits.BulkRequest{Filter: bulkCutoff(), AmountCents: 10000, Reason: "December goodwill credit", Campaign: bulkCampaign, ActorID: "admin-1"}
	first, err := service.BulkCreate(context.Background(), request)
	if err != nil || first.Granted != 2 || first.Applied != 1 || first.Pending != 1 || first.Failed != 0 || !first.Done {
		t.Fatalf("first = %+v err=%v", first, err)
	}
	second, err := service.BulkCreate(context.Background(), request)
	if err != nil || second.Granted != 0 || second.SkippedAlready != 2 {
		t.Fatalf("a rerun must grant 0 more: %+v err=%v", second, err)
	}
	if balanceOf(t, store, accepted) != bulkAmount || balanceOf(t, store, waiting) != 0 || balanceOf(t, store, "org-cat") != 0 {
		t.Fatal("balances after the run are wrong")
	}
	if _, err := service.AcceptTerms(context.Background(), "bob", creditsTerms); err != nil {
		t.Fatal(err)
	}
	// Accepting the terms lands the waiting campaign grant and the sign-up credit every verified account gets.
	if got, want := balanceOf(t, store, waiting), bulkAmount+trialRules().TrialAmount; got != want {
		t.Fatalf("after acceptance balance = %d, want %d", got, want)
	}
	creditInvariant(t, store, accepted)
	creditInvariant(t, store, waiting)
}
