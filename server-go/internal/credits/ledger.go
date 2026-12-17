package credits

import (
	"context"
	"time"
)

// Rules are the numbers every grant and adjustment follows; all of them are
// configuration.
type Rules struct {
	TrialAmount  Micros
	TrialDays    int
	TrialCap     int
	AdminCap     Micros
	TermsVersion string
	// Metered is true once a usage meter runs: lots then wait for each org's meter watermark.
	Metered bool
	// NoExpiryBefore is the day usage billing starts; while metered, no lot expires before it, so
	// credit is never lost to a clock that runs before anything is charged. Zero means no such day.
	NoExpiryBefore time.Time
}

// GrantOutcome says what a grant attempt did.
type GrantOutcome string

const (
	OutcomeGranted         GrantOutcome = "granted"
	OutcomeAlreadyGranted  GrantOutcome = "already_granted"
	OutcomeWaitlisted      GrantOutcome = "waitlisted"
	OutcomeNeedsTerms      GrantOutcome = "needs_terms"
	OutcomeNotEligible     GrantOutcome = "not_eligible"
	OutcomeIdentityClaimed GrantOutcome = "identity_claimed"
	OutcomeNoFreeOrg       GrantOutcome = "no_free_org"
)

// GrantResult is the outcome and, when credit landed, where.
type GrantResult struct {
	Outcome GrantOutcome
	OrgID   string
	EntryID int64
}

// DebitRequest is one usage charge for a billing period (UTC).
type DebitRequest struct {
	OrgID          string
	Amount         Micros
	PeriodStart    time.Time
	PeriodEnd      time.Time
	IdempotencyKey string
	Details        map[string]any
}

// DebitResult is what a debit took. Uncovered is what the lots could not pay;
// it is recorded on the entry and never makes the balance negative.
type DebitResult struct {
	EntryID   int64
	Taken     Micros
	Uncovered Micros
	Replayed  bool
}

// AuditRecord is the audit row an admin action writes in the same transaction
// as its ledger entry.
type AuditRecord struct {
	UserID     string
	Action     string
	Resource   string
	ResourceID string
	Details    string
	IPAddress  string
}

// Adjustment is an admin grant (positive) or adjustment (negative).
type Adjustment struct {
	OrgID          string
	Amount         Micros
	Actor          string
	Reason         string
	IdempotencyKey string
	ExpiresAt      *time.Time
	Audit          AuditRecord
	// Details is kept on the ledger entry; nil keeps none.
	Details map[string]any
}

// Statement is one UTC month of an org's ledger.
type Statement struct {
	Month   string  `json:"month"`
	Opening Micros  `json:"openingMicros"`
	Closing Micros  `json:"closingMicros"`
	Entries []Entry `json:"entries"`
}

// TrialState is where a person stands with the sign-up credit.
type TrialState struct {
	State    string `json:"state"`
	Position int    `json:"position,omitempty"`
}

// Ledger is the credit store. Every method that changes money runs in one
// transaction.
type Ledger interface {
	CreditAccount(ctx context.Context, orgID string) (Account, error)
	CreditEntries(ctx context.Context, orgID string, beforeID int64, limit int) ([]Entry, error)
	CreditStatement(ctx context.Context, orgID string, month time.Time) (Statement, error)
	// CreditUsageBurn is what usage drew per UTC day since `from`.
	CreditUsageBurn(ctx context.Context, orgID string, from time.Time) (UsageBurn, error)
	DebitCredit(ctx context.Context, request DebitRequest) (DebitResult, error)
	AdjustCredit(ctx context.Context, adjustment Adjustment, now time.Time) (Entry, error)
	// ExpireCreditLots ends lots whose date has passed. With requireWatermark a lot also waits for its
	// org's meter watermark to reach the date; without it the clock alone decides.
	ExpireCreditLots(ctx context.Context, now time.Time, requireWatermark bool) (int, error)
	CreditMeterWatermark(ctx context.Context, orgID string) (time.Time, bool, error)
	AdvanceCreditMeterWatermark(ctx context.Context, orgID string, to time.Time) error

	AcceptCreditTerms(ctx context.Context, userID, version string, now time.Time) error
	CreditTermsVersion(ctx context.Context, userID string) (string, error)
	GrantCreditTrial(ctx context.Context, userID string, rules Rules, now time.Time) (GrantResult, error)
	PendingCreditTrialUsers(ctx context.Context, termsVersion string, limit int) ([]string, error)
	CreditWaitlist(ctx context.Context, limit int) ([]string, error)
	CreditTrialState(ctx context.Context, userID string) (TrialState, error)
	CreditOrgExists(ctx context.Context, orgID string) (bool, error)

	// BulkAudience is the orgs a filter matches, ordered by org id and read after afterOrgID; Count is the
	// total over the rows read. campaign names the grants an exclusion looks at.
	BulkAudience(ctx context.Context, filter BulkFilter, campaign, afterOrgID string, limit int) (BulkAudience, error)
	// BulkStartCampaign records the campaign and its one audit row, once. When the campaign exists it
	// answers the stored one and created is false.
	BulkStartCampaign(ctx context.Context, campaign BulkCampaign, audit AuditRecord, now time.Time) (stored BulkCampaign, created bool, err error)
	// BulkGrantOrg gives one org its share, once per campaign, in the ledger's own transaction.
	BulkGrantOrg(ctx context.Context, grant BulkGrant, termsVersion string, now time.Time) (BulkOutcome, error)
	BulkCampaigns(ctx context.Context) ([]BulkCampaignTotals, error)
	// ApplyPendingBulkGrants lands every pending grant of the person's orgs once they hold the terms.
	ApplyPendingBulkGrants(ctx context.Context, userID, termsVersion string, now time.Time) (int, error)
}
