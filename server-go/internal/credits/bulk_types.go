package credits

import (
	"errors"
	"time"
)

// BulkFilter picks the orgs of a bulk grant. Only an active, email-verified, human,
// non-suspended account's own org is ever in the audience; the filter narrows it.
type BulkFilter struct {
	// CreatedBefore keeps accounts created before this instant.
	CreatedBefore time.Time `json:"createdBefore"`
	// ExcludeGranted leaves out orgs that already hold a grant of the campaign being previewed or run.
	ExcludeGranted bool `json:"excludeGranted"`
}

// BulkRow is one org in an audience, with the owner's address.
type BulkRow struct {
	OrgID      string `json:"orgId"`
	OwnerID    string `json:"ownerId"`
	OwnerEmail string `json:"ownerEmail"`
}

// BulkAudience is how many orgs match, and the first of them.
type BulkAudience struct {
	Count int       `json:"count"`
	Rows  []BulkRow `json:"rows"`
}

// BulkCampaign is one named grant to many orgs.
type BulkCampaign struct {
	Campaign     string     `json:"campaign"`
	AmountMicros Micros     `json:"amountMicros"`
	Reason       string     `json:"reason"`
	CreatedBy    string     `json:"createdBy"`
	CreatedAt    time.Time  `json:"createdAt"`
	Filter       BulkFilter `json:"filter"`
}

// BulkCampaignTotals is a campaign with what it has reached so far.
type BulkCampaignTotals struct {
	BulkCampaign
	Orgs          int    `json:"orgs"`
	Applied       int    `json:"applied"`
	Pending       int    `json:"pending"`
	AppliedMicros Micros `json:"appliedMicros"`
	PendingMicros Micros `json:"pendingMicros"`
}

// BulkGrant is one org's share of a campaign.
type BulkGrant struct {
	Campaign string
	OrgID    string
	Amount   Micros
	Reason   string
	Actor    string
}

// BulkOutcome is what one org's grant did.
type BulkOutcome string

const (
	// BulkApplied: the owner had accepted the terms, so the credit is in the ledger.
	BulkApplied BulkOutcome = "applied"
	// BulkPending: recorded, waiting for the owner to accept the terms.
	BulkPending BulkOutcome = "pending"
	// BulkAlready: the org already holds a grant of this campaign.
	BulkAlready BulkOutcome = "already"
	// BulkIneligible: the account stopped matching between the preview and the grant.
	BulkIneligible BulkOutcome = "ineligible"
)

// BulkRequest is a campaign to run.
type BulkRequest struct {
	Filter      BulkFilter
	AmountCents int64
	Reason      string
	Campaign    string
	ActorID     string
	IPAddress   string
}

// BulkProgress is what a run did. Done is false when the run stopped before the end of the audience;
// run the same campaign again to carry on.
type BulkProgress struct {
	Campaign          string `json:"campaign"`
	Granted           int    `json:"granted"`
	Applied           int    `json:"applied"`
	Pending           int    `json:"pending"`
	SkippedAlready    int    `json:"skippedAlready"`
	SkippedIneligible int    `json:"skippedIneligible"`
	Failed            int    `json:"failed"`
	Done              bool   `json:"done"`
}

var (
	ErrCampaignKey      = errors.New("credits: the campaign key must be 3 to 64 letters, digits, dots, dashes, underscores or colons")
	ErrCampaignConflict = errors.New("credits: the campaign exists with a different amount or reason")
	ErrCutoffRequired   = errors.New("credits: a created-before time is required")
)
