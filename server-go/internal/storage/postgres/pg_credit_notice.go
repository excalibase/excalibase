package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/creditnotice"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// CreditNoticeStore is the sent-log behind the mails about credit running out (EXC-866 C.6).
// It satisfies creditnotice.Store.
type CreditNoticeStore struct {
	db *sql.DB
}

var _ creditnotice.Store = (*CreditNoticeStore)(nil)

func NewCreditNoticeStore(store *Store) *CreditNoticeStore { return &CreditNoticeStore{db: store.db} }

// Now is the database clock, the one the grace period is measured on.
func (n *CreditNoticeStore) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := n.db.QueryRowContext(ctx, `SELECT now()`).Scan(&now)
	return now.UTC(), err
}

// Audience is the org's name and the addresses of its owner and admins: only people whose email is
// verified and whose account is active. A developer or viewer is never told, nor is anyone of another org.
func (n *CreditNoticeStore) Audience(ctx context.Context, orgID string) (creditnotice.Audience, error) {
	var audience creditnotice.Audience
	if err := n.db.QueryRowContext(ctx, `SELECT name FROM orgs WHERE id = $1`, orgID).Scan(&audience.OrgName); err != nil {
		return audience, err
	}
	rows, err := n.db.QueryContext(ctx, `
		SELECT DISTINCT u.email
		FROM orgs o
		JOIN users u ON u.id = o.owner_id
		          OR u.id IN (SELECT m.user_id FROM org_members m WHERE m.org_id = o.id AND m.role = ANY($2))
		WHERE o.id = $1 AND u.active AND u.email_verified_at IS NOT NULL AND position('@' in u.email) > 1
		ORDER BY u.email`, orgID, pq.Array([]string{domain.OrgRoleOwner, domain.OrgRoleAdmin}))
	if err != nil {
		return audience, err
	}
	defer rows.Close()
	for rows.Next() {
		var address string
		if err := rows.Scan(&address); err != nil {
			return audience, err
		}
		audience.Recipients = append(audience.Recipients, address)
	}
	return audience, rows.Err()
}

func (n *CreditNoticeStore) Notices(ctx context.Context, orgID string, graceStart time.Time) (map[creditnotice.Event]creditnotice.Notice, error) {
	rows, err := n.db.QueryContext(ctx,
		`SELECT event, details, created_at FROM credit_notice_events WHERE org_id = $1 AND grace_start = $2`, orgID, graceStart)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	notices := map[creditnotice.Event]creditnotice.Notice{}
	for rows.Next() {
		notice := creditnotice.Notice{OrgID: orgID, GraceStart: graceStart}
		var event string
		var details []byte
		if err := rows.Scan(&event, &details, &notice.CreatedAt); err != nil {
			return nil, err
		}
		notice.Event = creditnotice.Event(event)
		if err := json.Unmarshal(details, &notice.Details); err != nil {
			return nil, fmt.Errorf("details of the %s notice: %w", event, err)
		}
		notices[notice.Event] = notice
	}
	return notices, rows.Err()
}

func (n *CreditNoticeStore) OpenPauses(ctx context.Context) ([]creditnotice.Notice, error) {
	rows, err := n.db.QueryContext(ctx, `
		SELECT p.org_id, p.grace_start, p.details, p.created_at
		FROM credit_notice_events p
		WHERE p.event = $1
		  AND NOT EXISTS (SELECT 1 FROM credit_notice_events r
		                  WHERE r.org_id = p.org_id AND r.grace_start = p.grace_start AND r.event = $2)
		ORDER BY p.created_at`, string(creditnotice.EventPaused), string(creditnotice.EventResumed))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var open []creditnotice.Notice
	for rows.Next() {
		notice := creditnotice.Notice{Event: creditnotice.EventPaused}
		var details []byte
		if err := rows.Scan(&notice.OrgID, &notice.GraceStart, &details, &notice.CreatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(details, &notice.Details); err != nil {
			return nil, fmt.Errorf("details of a paused notice of org %s: %w", notice.OrgID, err)
		}
		notice.GraceStart = notice.GraceStart.UTC()
		open = append(open, notice)
	}
	return open, rows.Err()
}

// Create writes the event and a pending delivery per recipient in one transaction. The event row is
// the sent-log key (org, event, grace start): a second Create for it, from a restart or another
// replica, changes nothing and reports false.
func (n *CreditNoticeStore) Create(ctx context.Context, notice creditnotice.Notice, recipients []string) (bool, error) {
	details, err := json.Marshal(notice.Details)
	if err != nil {
		return false, err
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO credit_notice_events (org_id, event, grace_start, details) VALUES ($1, $2, $3, $4)
		ON CONFLICT (org_id, event, grace_start) DO NOTHING`, notice.OrgID, string(notice.Event), notice.GraceStart, details)
	if err != nil {
		return false, err
	}
	if inserted, err := result.RowsAffected(); err != nil || inserted == 0 {
		return false, err
	}
	for _, recipient := range recipients {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO credit_notice_deliveries (org_id, event, grace_start, recipient) VALUES ($1, $2, $3, $4)
			ON CONFLICT DO NOTHING`, notice.OrgID, string(notice.Event), notice.GraceStart, recipient); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func (n *CreditNoticeStore) GraceOn(ctx context.Context, orgID string, graceStart time.Time) (bool, error) {
	var on bool
	err := n.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM credit_zero_orgs WHERE org_id = $1 AND since = $2)`, orgID, graceStart).Scan(&on)
	return on, err
}

// ClaimDue marks due deliveries as sending, counting the attempt, so no other replica or restart
// takes them: from here a delivery is finished by Sent, Retry, GiveUp or Skip, or it is lost to a crash.
func (n *CreditNoticeStore) ClaimDue(ctx context.Context, limit int) ([]creditnotice.Delivery, error) {
	rows, err := n.db.QueryContext(ctx, `
		WITH due AS (
			SELECT org_id, event, grace_start, recipient FROM credit_notice_deliveries
			WHERE status = 'pending' AND next_attempt_at <= now()
			ORDER BY next_attempt_at, org_id, recipient
			LIMIT $1 FOR UPDATE SKIP LOCKED),
		claimed AS (
			UPDATE credit_notice_deliveries d SET status = 'sending', attempts = d.attempts + 1, updated_at = now()
			FROM due WHERE d.org_id = due.org_id AND d.event = due.event AND d.grace_start = due.grace_start AND d.recipient = due.recipient
			RETURNING d.org_id, d.event, d.grace_start, d.recipient, d.attempts)
		SELECT c.org_id, c.event, c.grace_start, c.recipient, c.attempts, e.details, e.created_at
		FROM claimed c JOIN credit_notice_events e ON e.org_id = c.org_id AND e.event = c.event AND e.grace_start = c.grace_start
		ORDER BY c.org_id, c.recipient`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claimed []creditnotice.Delivery
	for rows.Next() {
		var d creditnotice.Delivery
		var event string
		var details []byte
		if err := rows.Scan(&d.OrgID, &event, &d.GraceStart, &d.Recipient, &d.Attempts, &details, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.Event, d.GraceStart = creditnotice.Event(event), d.GraceStart.UTC()
		if err := json.Unmarshal(details, &d.Details); err != nil {
			return nil, fmt.Errorf("details of the %s notice: %w", event, err)
		}
		claimed = append(claimed, d)
	}
	return claimed, rows.Err()
}

func (n *CreditNoticeStore) settle(ctx context.Context, d creditnotice.Delivery, status, cause string, retryAt *time.Time) error {
	_, err := n.db.ExecContext(ctx, `
		UPDATE credit_notice_deliveries
		SET status = $5, last_error = $6, updated_at = now(), next_attempt_at = COALESCE($7, next_attempt_at)
		WHERE org_id = $1 AND event = $2 AND grace_start = $3 AND recipient = $4 AND status = 'sending'`,
		d.OrgID, string(d.Event), d.GraceStart, d.Recipient, status, cause, retryAt)
	return err
}

func (n *CreditNoticeStore) Sent(ctx context.Context, d creditnotice.Delivery) error {
	return n.settle(ctx, d, "sent", "", nil)
}

func (n *CreditNoticeStore) Retry(ctx context.Context, d creditnotice.Delivery, at time.Time, cause string) error {
	return n.settle(ctx, d, "pending", cause, &at)
}

func (n *CreditNoticeStore) GiveUp(ctx context.Context, d creditnotice.Delivery, cause string) error {
	return n.settle(ctx, d, "failed", cause, nil)
}

func (n *CreditNoticeStore) Skip(ctx context.Context, d creditnotice.Delivery, reason string) error {
	return n.settle(ctx, d, "skipped", reason, nil)
}

// AbandonUnknown gives up sends that began and never recorded an outcome. They are not retried: the
// mail may already have gone, and the same warning twice is worse than a missed one.
func (n *CreditNoticeStore) AbandonUnknown(ctx context.Context, age time.Duration) (int, error) {
	result, err := n.db.ExecContext(ctx, `
		UPDATE credit_notice_deliveries
		SET status = 'failed', last_error = 'no outcome was recorded (the process stopped mid-send); not sent again', updated_at = now()
		WHERE status = 'sending' AND updated_at < now() - make_interval(secs => $1)`, age.Seconds())
	if err != nil {
		return 0, err
	}
	lost, err := result.RowsAffected()
	return int(lost), err
}

// PurgeOrphans drops what outlived its org; the deliveries go with their event.
func (n *CreditNoticeStore) PurgeOrphans(ctx context.Context) error {
	_, err := n.db.ExecContext(ctx, `DELETE FROM credit_notice_events e WHERE NOT EXISTS (SELECT 1 FROM orgs o WHERE o.id = e.org_id)`)
	return err
}
