package credits

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// BulkPreviewRows is how many rows a preview lists.
	BulkPreviewRows = 500
	// bulkBatch is how many orgs are read at a time; bulkMaxPerCall is how many one run reaches before it
	// stops and asks to be run again, so one request never runs for ever.
	bulkBatch          = 100
	bulkMaxPerCall     = 5000
	microsPerCent      = 10_000
	bulkAuditAction    = "admin.credit_bulk_grant"
	bulkAuditDetailFmt = "campaign=%s amount_micros=%d reason=%q created_before=%s exclude_granted=%t"
)

var campaignKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{2,63}$`)

// BulkPreview counts the orgs a filter reaches and lists the first of them.
func (s *Service) BulkPreview(ctx context.Context, filter BulkFilter, campaign string) (BulkAudience, error) {
	if filter.CreatedBefore.IsZero() {
		return BulkAudience{}, ErrCutoffRequired
	}
	if campaign != "" && !campaignKeyPattern.MatchString(campaign) {
		return BulkAudience{}, ErrCampaignKey
	}
	return s.ledger.BulkAudience(ctx, filter, campaign, "", BulkPreviewRows)
}

// BulkCampaigns lists every campaign with what it has reached.
func (s *Service) BulkCampaigns(ctx context.Context) ([]BulkCampaignTotals, error) {
	return s.ledger.BulkCampaigns(ctx)
}

func (s *Service) bulkLimits() (batch, perCall int) {
	batch, perCall = s.bulkBatch, s.bulkMaxPerCall
	if batch <= 0 {
		batch = bulkBatch
	}
	if perCall <= 0 {
		perCall = bulkMaxPerCall
	}
	return batch, perCall
}

// CheckBulk is every check of a campaign that needs no store.
func (s *Service) CheckBulk(request BulkRequest) error {
	_, err := s.validateBulk(request)
	return err
}

func (s *Service) validateBulk(request BulkRequest) (string, error) {
	reason := strings.TrimSpace(request.Reason)
	if n := utf8.RuneCountInString(reason); n < MinReasonLength || n > MaxReasonLength {
		return "", ErrReasonLength
	}
	if !campaignKeyPattern.MatchString(request.Campaign) {
		return "", ErrCampaignKey
	}
	if request.Filter.CreatedBefore.IsZero() {
		return "", ErrCutoffRequired
	}
	if request.AmountCents <= 0 {
		return "", ErrInvalidAmount
	}
	if Micros(request.AmountCents)*microsPerCent > s.rules.AdminCap {
		return "", ErrAboveCap
	}
	return reason, nil
}

// BulkCreate grants one amount to every org the filter reaches, once per campaign. Running the same
// campaign again carries on where it stopped and grants nothing twice. The credit lands now for an org
// whose owner holds the current terms; for any other it is recorded as pending and lands on acceptance.
func (s *Service) BulkCreate(ctx context.Context, request BulkRequest) (BulkProgress, error) {
	progress := BulkProgress{Campaign: request.Campaign}
	reason, err := s.validateBulk(request)
	if err != nil {
		return progress, err
	}
	amount := Micros(request.AmountCents) * microsPerCent
	now := s.now()
	stored, created, err := s.ledger.BulkStartCampaign(ctx, BulkCampaign{
		Campaign: request.Campaign, AmountMicros: amount, Reason: reason, CreatedBy: request.ActorID, CreatedAt: now, Filter: request.Filter,
	}, AuditRecord{
		UserID: request.ActorID, Action: bulkAuditAction, Resource: "credit_campaign", ResourceID: request.Campaign, IPAddress: request.IPAddress,
		Details: fmt.Sprintf(bulkAuditDetailFmt, request.Campaign, int64(amount), reason, request.Filter.CreatedBefore.UTC().Format("2006-01-02T15:04:05Z"), request.Filter.ExcludeGranted),
	}, now)
	if err != nil {
		return progress, err
	}
	if !created && (stored.AmountMicros != amount || stored.Reason != reason) {
		return progress, ErrCampaignConflict
	}
	return s.runBulk(ctx, request, amount, reason, progress)
}

func (s *Service) runBulk(ctx context.Context, request BulkRequest, amount Micros, reason string, progress BulkProgress) (BulkProgress, error) {
	batch, perCall := s.bulkLimits()
	after, reached := "", 0
	for {
		page, err := s.ledger.BulkAudience(ctx, request.Filter, request.Campaign, after, batch)
		if err != nil {
			return progress, err
		}
		for _, row := range page.Rows {
			after = row.OrgID
			if s.grantOne(ctx, request, row, amount, reason, &progress) {
				reached++
			}
			if reached >= perCall {
				return progress, ctx.Err()
			}
		}
		if len(page.Rows) < batch {
			progress.Done = true
			return progress, nil
		}
		if err := ctx.Err(); err != nil {
			return progress, err
		}
	}
}

func (s *Service) grantOne(ctx context.Context, request BulkRequest, row BulkRow, amount Micros, reason string, progress *BulkProgress) (worked bool) {
	outcome, err := s.ledger.BulkGrantOrg(ctx, BulkGrant{Campaign: request.Campaign, OrgID: row.OrgID, Amount: amount, Reason: reason, Actor: request.ActorID}, s.rules.TermsVersion, s.now())
	switch {
	case err != nil:
		log.Printf("ERROR: credits: bulk grant %s to %s: %v", request.Campaign, row.OrgID, err)
		progress.Failed++
	case outcome == BulkApplied:
		progress.Granted++
		progress.Applied++
	case outcome == BulkPending:
		progress.Granted++
		progress.Pending++
	case outcome == BulkAlready:
		progress.SkippedAlready++
		return false
	default:
		progress.SkippedIneligible++
	}
	return true
}

// IsBulkInputError says the request itself was refused, which the caller can fix.
func IsBulkInputError(err error) bool {
	return errors.Is(err, ErrReasonLength) || errors.Is(err, ErrCampaignKey) || errors.Is(err, ErrCutoffRequired) ||
		errors.Is(err, ErrInvalidAmount) || errors.Is(err, ErrAboveCap)
}
