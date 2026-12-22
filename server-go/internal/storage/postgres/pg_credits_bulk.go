package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
)

const creditBulkKeyFormat = "bulk:%s:%s"

// creditBulkLockSpace serialises, per org, a campaign run with an acceptance applying what waits on the org.
const creditBulkLockSpace = 940

// lockBulkGrants takes that lock for the transaction. It is not the org's account row: an org that was given
// no credit yet must hold no account, because an empty account reads as credit used up.
func lockBulkGrants(ctx context.Context, tx *sql.Tx, orgID string) error {
	_, err := tx.ExecContext(ctx, lockPersonSQL, creditBulkLockSpace, orgID)
	return err
}

// bulkAudienceSQL is the orgs of the accounts a bulk grant may reach: active, email-verified, human and not
// suspended, each with its oldest own org. $1 is the created-before cutoff, $2 the campaign an exclusion
// looks at (” leaves nothing out), $3 the org id to read after and $4 the page size.
const bulkAudienceSQL = `SELECT o.id, u.id, u.email, count(*) OVER ()
	FROM users u
	JOIN orgs o ON o.id = (SELECT o2.id FROM orgs o2 WHERE o2.owner_id = u.id ORDER BY o2.created_at, o2.id LIMIT 1)
	WHERE u.active AND u.email_verified_at IS NOT NULL AND COALESCE(NULLIF(u.kind, ''), 'human') = 'human'
	  AND NOT EXISTS (SELECT 1 FROM abuse_suspensions a WHERE a.user_id = u.id)
	  AND u.created_at < $1
	  AND ($2 = '' OR NOT EXISTS (SELECT 1 FROM credit_bulk_grants g WHERE g.campaign = $2 AND g.org_id = o.id))
	  AND o.id > $3
	ORDER BY o.id LIMIT $4`

func (s *Store) BulkAudience(ctx context.Context, filter credits.BulkFilter, campaign, afterOrgID string, limit int) (credits.BulkAudience, error) {
	excluded := ""
	if filter.ExcludeGranted {
		excluded = campaign
	}
	rows, err := s.db.QueryContext(ctx, bulkAudienceSQL, filter.CreatedBefore.UTC(), excluded, afterOrgID, limit)
	if err != nil {
		return credits.BulkAudience{}, err
	}
	defer rows.Close()
	audience := credits.BulkAudience{Rows: []credits.BulkRow{}}
	for rows.Next() {
		var row credits.BulkRow
		if err := rows.Scan(&row.OrgID, &row.OwnerID, &row.OwnerEmail, &audience.Count); err != nil {
			return credits.BulkAudience{}, err
		}
		audience.Rows = append(audience.Rows, row)
	}
	return audience, rows.Err()
}

func (s *Store) BulkStartCampaign(ctx context.Context, campaign credits.BulkCampaign, audit credits.AuditRecord, now time.Time) (credits.BulkCampaign, bool, error) {
	filter, err := json.Marshal(campaign.Filter)
	if err != nil {
		return credits.BulkCampaign{}, false, err
	}
	created := false
	err = s.inCreditTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx,
			`INSERT INTO credit_bulk_campaigns (campaign, amount_micros, reason, filter, created_by, created_at) VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (campaign) DO NOTHING`,
			campaign.Campaign, int64(campaign.AmountMicros), campaign.Reason, filter, campaign.CreatedBy, now.UTC())
		if err != nil {
			return err
		}
		if inserted, err := result.RowsAffected(); err != nil || inserted == 0 {
			return err
		}
		created = true
		return insertCreditAudit(ctx, tx, audit, now)
	})
	if err != nil || created {
		return campaign, created, err
	}
	stored, err := s.bulkCampaign(ctx, campaign.Campaign)
	return stored, false, err
}

func (s *Store) bulkCampaign(ctx context.Context, name string) (credits.BulkCampaign, error) {
	var stored credits.BulkCampaign
	var amount int64
	var filter []byte
	err := s.db.QueryRowContext(ctx,
		`SELECT campaign, amount_micros, reason, filter, created_by, created_at FROM credit_bulk_campaigns WHERE campaign = $1`, name).
		Scan(&stored.Campaign, &amount, &stored.Reason, &filter, &stored.CreatedBy, &stored.CreatedAt)
	if err != nil {
		return stored, err
	}
	stored.AmountMicros, stored.CreatedAt = credits.Micros(amount), stored.CreatedAt.UTC()
	return stored, json.Unmarshal(filter, &stored.Filter)
}

// bulkTargetSQL reads the owner of an org when the owner may still be paid, and whether they hold the
// terms $2. No row: the account no longer matches the audience.
const bulkTargetSQL = `SELECT u.id, EXISTS (SELECT 1 FROM credit_terms_acceptances t WHERE t.user_id = u.id AND t.terms_version = $2)
	FROM orgs o JOIN users u ON u.id = o.owner_id
	WHERE o.id = $1 AND u.active AND u.email_verified_at IS NOT NULL AND COALESCE(NULLIF(u.kind, ''), 'human') = 'human'
	  AND NOT EXISTS (SELECT 1 FROM abuse_suspensions a WHERE a.user_id = u.id)`

// BulkGrantOrg gives one org its share of a campaign in one transaction. The org's grant lock is taken
// first, and acceptance applies pending grants under the same lock, so a grant racing an acceptance
// is applied by one of the two and never by both.
func (s *Store) BulkGrantOrg(ctx context.Context, grant credits.BulkGrant, termsVersion string, now time.Time) (credits.BulkOutcome, error) {
	outcome := credits.BulkAlready
	err := s.inCreditTx(ctx, func(tx *sql.Tx) error {
		var err error
		outcome, err = bulkGrantInTx(ctx, tx, grant, termsVersion, now)
		return err
	})
	return outcome, err
}

func bulkGrantInTx(ctx context.Context, tx *sql.Tx, grant credits.BulkGrant, termsVersion string, now time.Time) (credits.BulkOutcome, error) {
	if err := lockBulkGrants(ctx, tx, grant.OrgID); err != nil {
		return "", err
	}
	var userID string
	var accepted bool
	err := tx.QueryRowContext(ctx, bulkTargetSQL, grant.OrgID, termsVersion).Scan(&userID, &accepted)
	if errors.Is(err, sql.ErrNoRows) {
		return credits.BulkIneligible, nil
	}
	if err != nil {
		return "", err
	}
	result, err := tx.ExecContext(ctx,
		`INSERT INTO credit_bulk_grants (campaign, org_id, user_id, amount_micros, status, created_at) VALUES ($1, $2, $3, $4, 'pending', $5) ON CONFLICT (campaign, org_id) DO NOTHING`,
		grant.Campaign, grant.OrgID, userID, int64(grant.Amount), now.UTC())
	if err != nil {
		return "", err
	}
	if inserted, err := result.RowsAffected(); err != nil || inserted == 0 {
		return credits.BulkAlready, err
	}
	if !accepted {
		return credits.BulkPending, nil
	}
	return credits.BulkApplied, applyBulkGrant(ctx, tx, grant, now)
}

// applyBulkGrant puts a recorded grant in the ledger through the same entry, lot and balance writes the
// single-org admin grant uses, and marks it applied.
func applyBulkGrant(ctx context.Context, tx *sql.Tx, grant credits.BulkGrant, now time.Time) error {
	if _, err := lockCreditAccount(ctx, tx, grant.OrgID, now); err != nil {
		return err
	}
	entry, err := applyAdjustment(ctx, tx, credits.Adjustment{
		OrgID: grant.OrgID, Amount: grant.Amount, Actor: grant.Actor, Reason: grant.Reason,
		Details: map[string]any{"campaign": grant.Campaign},
	}, fmt.Sprintf(creditBulkKeyFormat, grant.Campaign, grant.OrgID), now)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE credit_bulk_grants SET status = 'applied', entry_id = $3, applied_at = $4 WHERE campaign = $1 AND org_id = $2`,
		grant.Campaign, grant.OrgID, entry.ID, now.UTC())
	return err
}

func (s *Store) BulkCampaigns(ctx context.Context) ([]credits.BulkCampaignTotals, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT c.campaign, c.amount_micros, c.reason, c.filter, c.created_by, c.created_at,
		        count(g.org_id), count(g.org_id) FILTER (WHERE g.status = 'applied'), count(g.org_id) FILTER (WHERE g.status = 'pending'),
		        COALESCE(sum(g.amount_micros) FILTER (WHERE g.status = 'applied'), 0), COALESCE(sum(g.amount_micros) FILTER (WHERE g.status = 'pending'), 0)
		 FROM credit_bulk_campaigns c LEFT JOIN credit_bulk_grants g ON g.campaign = c.campaign
		 GROUP BY c.campaign ORDER BY c.created_at DESC, c.campaign`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []credits.BulkCampaignTotals{}
	for rows.Next() {
		var item credits.BulkCampaignTotals
		var amount, appliedMicros, pendingMicros int64
		var filter []byte
		if err := rows.Scan(&item.Campaign, &amount, &item.Reason, &filter, &item.CreatedBy, &item.CreatedAt,
			&item.Orgs, &item.Applied, &item.Pending, &appliedMicros, &pendingMicros); err != nil {
			return nil, err
		}
		item.AmountMicros, item.AppliedMicros, item.PendingMicros, item.CreatedAt = credits.Micros(amount), credits.Micros(appliedMicros), credits.Micros(pendingMicros), item.CreatedAt.UTC()
		if err := json.Unmarshal(filter, &item.Filter); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

// ownerPayableSQL says whether an org's owner holds the terms $2 and may still be paid.
const ownerPayableSQL = `SELECT EXISTS (
	SELECT 1 FROM orgs o JOIN users u ON u.id = o.owner_id
	JOIN credit_terms_acceptances t ON t.user_id = u.id AND t.terms_version = $2
	WHERE o.id = $1 AND u.active AND u.email_verified_at IS NOT NULL AND COALESCE(NULLIF(u.kind, ''), 'human') = 'human'
	  AND NOT EXISTS (SELECT 1 FROM abuse_suspensions a WHERE a.user_id = u.id))`

// waitingOfOrgSQL locks the grants waiting on an org, with what the ledger entry needs from the campaign.
const waitingOfOrgSQL = `SELECT g.campaign, g.amount_micros, COALESCE(c.reason, 'bulk credit'), COALESCE(c.created_by, 'system')
	FROM credit_bulk_grants g LEFT JOIN credit_bulk_campaigns c ON c.campaign = g.campaign
	WHERE g.org_id = $1 AND g.status = 'pending' ORDER BY g.campaign FOR UPDATE OF g`

// ApplyPendingBulkGrants lands the grants waiting on the person's own orgs now that they hold the terms.
// It looks at each org only under that org's grant lock, the lock a campaign run takes before it reads
// the terms: a run that read "not accepted" has committed its pending row before this looks, and a run
// that comes later reads the acceptance and applies at once. Either way a grant lands once.
func (s *Store) ApplyPendingBulkGrants(ctx context.Context, userID, termsVersion string, now time.Time) (int, error) {
	orgIDs, err := s.userIDs(ctx, `SELECT id FROM orgs WHERE owner_id = $1 ORDER BY created_at, id`, userID)
	if err != nil {
		return 0, err
	}
	applied := 0
	for _, orgID := range orgIDs {
		n, err := s.applyWaitingOfOrg(ctx, orgID, termsVersion, now)
		applied += n
		if err != nil {
			return applied, err
		}
	}
	return applied, nil
}

func (s *Store) applyWaitingOfOrg(ctx context.Context, orgID, termsVersion string, now time.Time) (int, error) {
	applied := 0
	err := s.inCreditTx(ctx, func(tx *sql.Tx) error {
		if err := lockBulkGrants(ctx, tx, orgID); err != nil {
			return err
		}
		var payable bool
		if err := tx.QueryRowContext(ctx, ownerPayableSQL, orgID, termsVersion).Scan(&payable); err != nil || !payable {
			return err
		}
		waiting, err := waitingOfOrg(ctx, tx, orgID)
		if err != nil {
			return err
		}
		for _, grant := range waiting {
			if err := applyBulkGrant(ctx, tx, grant, now); err != nil {
				return err
			}
		}
		applied = len(waiting)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return applied, nil
}

func waitingOfOrg(ctx context.Context, tx *sql.Tx, orgID string) ([]credits.BulkGrant, error) {
	rows, err := tx.QueryContext(ctx, waitingOfOrgSQL, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var waiting []credits.BulkGrant
	for rows.Next() {
		grant := credits.BulkGrant{OrgID: orgID}
		var amount int64
		if err := rows.Scan(&grant.Campaign, &amount, &grant.Reason, &grant.Actor); err != nil {
			return nil, err
		}
		grant.Amount = credits.Micros(amount)
		waiting = append(waiting, grant)
	}
	return waiting, rows.Err()
}
