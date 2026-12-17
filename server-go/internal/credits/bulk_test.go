package credits

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// bulkFake is an in-memory bulk side of the ledger: one grant per campaign and org, like the table.
type bulkFake struct {
	Ledger
	audience  []BulkRow
	campaigns map[string]BulkCampaign
	granted   map[string]BulkOutcome
	terms     map[string]bool
	failOrg   string
	audits    []AuditRecord
	applied   []string
	applyErr  error
	reads     int
}

func newBulkFake(count int) *bulkFake {
	f := &bulkFake{campaigns: map[string]BulkCampaign{}, granted: map[string]BulkOutcome{}, terms: map[string]bool{}}
	for i := 0; i < count; i++ {
		f.audience = append(f.audience, BulkRow{OrgID: fmt.Sprintf("org-%04d", i), OwnerID: fmt.Sprintf("user-%04d", i), OwnerEmail: fmt.Sprintf("u%d@example.test", i)})
	}
	return f
}

func (f *bulkFake) BulkAudience(_ context.Context, _ BulkFilter, _, after string, limit int) (BulkAudience, error) {
	f.reads++
	out := BulkAudience{}
	for _, row := range f.audience {
		if row.OrgID > after && len(out.Rows) < limit {
			out.Rows = append(out.Rows, row)
		}
	}
	out.Count = len(f.audience)
	return out, nil
}

func (f *bulkFake) BulkStartCampaign(_ context.Context, campaign BulkCampaign, audit AuditRecord, _ time.Time) (BulkCampaign, bool, error) {
	if stored, ok := f.campaigns[campaign.Campaign]; ok {
		return stored, false, nil
	}
	f.campaigns[campaign.Campaign] = campaign
	f.audits = append(f.audits, audit)
	return campaign, true, nil
}

func (f *bulkFake) BulkGrantOrg(_ context.Context, grant BulkGrant, _ string, _ time.Time) (BulkOutcome, error) {
	if grant.OrgID == f.failOrg {
		return "", errors.New("database is down")
	}
	key := grant.Campaign + "/" + grant.OrgID
	if _, ok := f.granted[key]; ok {
		return BulkAlready, nil
	}
	outcome := BulkPending
	if f.terms[grant.OrgID] {
		outcome = BulkApplied
	}
	f.granted[key] = outcome
	return outcome, nil
}

func (f *bulkFake) ApplyPendingBulkGrants(_ context.Context, userID, _ string, _ time.Time) (int, error) {
	f.applied = append(f.applied, userID)
	return 0, f.applyErr
}

func (f *bulkFake) AcceptCreditTerms(context.Context, string, string, time.Time) error { return nil }

func (f *bulkFake) GrantCreditTrial(context.Context, string, Rules, time.Time) (GrantResult, error) {
	return GrantResult{Outcome: OutcomeGranted}, nil
}

func bulkService(f *bulkFake) *Service {
	return NewService(f, testRules, func() time.Time { return serviceNow })
}

func goodBulk() BulkRequest {
	return BulkRequest{Filter: BulkFilter{CreatedBefore: serviceNow}, AmountCents: 10000, Reason: "December goodwill credit", Campaign: "dec-2026-goodwill", ActorID: "admin-1"}
}

func TestBulkCreateRefusesBadInputBeforeTouchingTheLedger(t *testing.T) {
	cases := map[string]func(*BulkRequest){
		"zero amount":     func(r *BulkRequest) { r.AmountCents = 0 },
		"negative amount": func(r *BulkRequest) { r.AmountCents = -5 },
		"above the cap":   func(r *BulkRequest) { r.AmountCents = 100001 },
		"blank reason":    func(r *BulkRequest) { r.Reason = "   " },
		"short reason":    func(r *BulkRequest) { r.Reason = "x" },
		"no campaign":     func(r *BulkRequest) { r.Campaign = "" },
		"spaced campaign": func(r *BulkRequest) { r.Campaign = "dec 2026" },
		"no cutoff":       func(r *BulkRequest) { r.Filter.CreatedBefore = time.Time{} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			fake := newBulkFake(3)
			request := goodBulk()
			mutate(&request)
			if _, err := bulkService(fake).BulkCreate(context.Background(), request); err == nil {
				t.Fatal("a bad request was accepted")
			}
			if len(fake.campaigns) != 0 || len(fake.granted) != 0 {
				t.Fatal("a refused request touched the ledger")
			}
		})
	}
}

func TestBulkCreateGrantsEveryOrgOnceAcrossBatches(t *testing.T) {
	fake := newBulkFake(250)
	for _, row := range fake.audience[:100] {
		fake.terms[row.OrgID] = true
	}
	service := bulkService(fake)
	first, err := service.BulkCreate(context.Background(), goodBulk())
	if err != nil {
		t.Fatal(err)
	}
	if first.Granted != 250 || first.Applied != 100 || first.Pending != 150 || first.Failed != 0 || first.SkippedAlready != 0 || !first.Done {
		t.Fatalf("first run = %+v", first)
	}
	if fake.reads < 3 {
		t.Fatalf("250 orgs must be read in batches, read %d times", fake.reads)
	}
	second, err := service.BulkCreate(context.Background(), goodBulk())
	if err != nil {
		t.Fatal(err)
	}
	if second.Granted != 0 || second.SkippedAlready != 250 || !second.Done {
		t.Fatalf("a rerun must grant nothing more: %+v", second)
	}
	if len(fake.audits) != 1 {
		t.Fatalf("one audit row per campaign, got %d", len(fake.audits))
	}
	audit := fake.audits[0]
	if audit.Action != "admin.credit_bulk_grant" || audit.UserID != "admin-1" || audit.ResourceID != "dec-2026-goodwill" {
		t.Fatalf("audit = %+v", audit)
	}
}

func TestBulkCreateCountsAFailureAndKeepsGoing(t *testing.T) {
	fake := newBulkFake(5)
	fake.failOrg = "org-0002"
	progress, err := bulkService(fake).BulkCreate(context.Background(), goodBulk())
	if err != nil {
		t.Fatal(err)
	}
	if progress.Failed != 1 || progress.Granted != 4 || !progress.Done {
		t.Fatalf("progress = %+v", progress)
	}
	fake.failOrg = ""
	resumed, err := bulkService(fake).BulkCreate(context.Background(), goodBulk())
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Granted != 1 || resumed.SkippedAlready != 4 || resumed.Failed != 0 {
		t.Fatalf("a rerun must finish the missed org only: %+v", resumed)
	}
}

func TestBulkCreateStopsAtTheCallLimitAndResumes(t *testing.T) {
	fake := newBulkFake(30)
	service := bulkService(fake)
	service.bulkBatch, service.bulkMaxPerCall = 10, 20
	first, err := service.BulkCreate(context.Background(), goodBulk())
	if err != nil {
		t.Fatal(err)
	}
	if first.Done || first.Granted != 20 {
		t.Fatalf("first = %+v, want 20 granted and not done", first)
	}
	second, err := service.BulkCreate(context.Background(), goodBulk())
	if err != nil {
		t.Fatal(err)
	}
	if !second.Done || second.Granted != 10 || second.SkippedAlready != 20 {
		t.Fatalf("second = %+v", second)
	}
}

func TestBulkCreateRefusesTheSameCampaignWithAnotherAmountOrReason(t *testing.T) {
	fake := newBulkFake(2)
	service := bulkService(fake)
	if _, err := service.BulkCreate(context.Background(), goodBulk()); err != nil {
		t.Fatal(err)
	}
	other := goodBulk()
	other.AmountCents = 20000
	if _, err := service.BulkCreate(context.Background(), other); !errors.Is(err, ErrCampaignConflict) {
		t.Fatalf("a different amount: err = %v", err)
	}
	other = goodBulk()
	other.Reason = "another written reason"
	if _, err := service.BulkCreate(context.Background(), other); !errors.Is(err, ErrCampaignConflict) {
		t.Fatalf("a different reason: err = %v", err)
	}
}

func TestBulkPreviewReturnsTheCountAndOnlyTheFirstRows(t *testing.T) {
	fake := newBulkFake(900)
	audience, err := bulkService(fake).BulkPreview(context.Background(), BulkFilter{CreatedBefore: serviceNow}, "")
	if err != nil {
		t.Fatal(err)
	}
	if audience.Count != 900 || len(audience.Rows) != BulkPreviewRows {
		t.Fatalf("count %d rows %d, want 900 and %d", audience.Count, len(audience.Rows), BulkPreviewRows)
	}
	if _, err := bulkService(fake).BulkPreview(context.Background(), BulkFilter{}, ""); !errors.Is(err, ErrCutoffRequired) {
		t.Fatalf("a preview with no cutoff: err = %v", err)
	}
}

func TestAcceptTermsAppliesPendingBulkGrantsAfterRecordingAcceptance(t *testing.T) {
	fake := newBulkFake(0)
	if _, err := bulkService(fake).AcceptTerms(context.Background(), "user-1", "terms-1"); err != nil {
		t.Fatal(err)
	}
	if got := fake.applied; len(got) != 1 || got[0] != "user-1" {
		t.Fatalf("applied for %v, want user-1", got)
	}
	fake.applyErr = errors.New("database is down")
	if _, err := bulkService(fake).AcceptTerms(context.Background(), "user-1", "terms-1"); err == nil {
		t.Fatal("a failed apply must not read as success")
	}
	fake.applied = nil
	if _, err := bulkService(fake).AcceptTerms(context.Background(), "user-1", "old-terms"); !errors.Is(err, ErrTermsVersion) || len(fake.applied) != 0 {
		t.Fatalf("an old terms version applies nothing: err=%v applied=%v", err, fake.applied)
	}
}

func (f *bulkFake) BulkCampaigns(context.Context) ([]BulkCampaignTotals, error) {
	return []BulkCampaignTotals{{BulkCampaign: BulkCampaign{Campaign: "c-1"}}}, nil
}

func TestBulkCampaignsAreListed(t *testing.T) {
	list, err := bulkService(newBulkFake(0)).BulkCampaigns(context.Background())
	if err != nil || len(list) != 1 || list[0].Campaign != "c-1" {
		t.Fatalf("list = %v, err = %v", list, err)
	}
}
