package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/creditnotice"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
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
	rows, err := n.audienceRows(ctx, orgID)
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

func (n *CreditNoticeStore) audienceRows(ctx context.Context, orgID string) (*sql.Rows, error) {
	return n.db.QueryContext(ctx, `
		SELECT DISTINCT u.email
		FROM users u
		WHERE u.id IN (SELECT a.user_id FROM iam_attachments a WHERE a.org_id = $1 AND a.scope = '*' AND a.managed_policy = ANY($2))
		  AND u.active AND u.email_verified_at IS NOT NULL AND position('@' in u.email) > 1
		ORDER BY u.email`, orgID, pq.Array(audiencePolicies))
}

// audiencePolicies are the managed policies of the owner and admin roles.
var audiencePolicies = []string{"OwnerAccess", "AdminAccess"}

// CanReceive re-checks one recipient at send time: a person demoted, removed or deactivated since the
// event was recorded is no longer mailed.
func (n *CreditNoticeStore) CanReceive(ctx context.Context, orgID, recipient string) (bool, error) {
	var can bool
	err := n.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM users u
			WHERE u.id IN (SELECT a.user_id FROM iam_attachments a WHERE a.org_id = $1 AND a.scope = '*' AND a.managed_policy = ANY($2))
			  AND u.active AND u.email_verified_at IS NOT NULL AND position('@' in u.email) > 1
			  AND u.email = $3)`, orgID, pq.Array(audiencePolicies), recipient).Scan(&can)
	return can, err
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
			INSERT INTO credit_notice_deliveries (org_id, event, grace_start, recipient, status) VALUES ($1, $2, $3, $4, 'pending')
			ON CONFLICT DO NOTHING`, notice.OrgID, string(notice.Event), notice.GraceStart, recipient); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// Replace turns the grace-start notice that names no pause into a warning dated now. The update takes
// the row's lock and matches only such a notice, so of two replicas one replaces it.
func (n *CreditNoticeStore) Replace(ctx context.Context, notice creditnotice.Notice, recipients []string) (bool, error) {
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
		UPDATE credit_notice_events SET details = $4, created_at = now()
		WHERE org_id = $1 AND event = $2 AND grace_start = $3 AND details ? 'nothingToPause'`,
		notice.OrgID, string(notice.Event), notice.GraceStart, details)
	if err != nil {
		return false, err
	}
	if replaced, err := result.RowsAffected(); err != nil || replaced == 0 {
		return false, err
	}
	for _, recipient := range recipients {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO credit_notice_deliveries (org_id, event, grace_start, recipient, status) VALUES ($1, $2, $3, $4, 'pending')
			ON CONFLICT (org_id, event, grace_start, recipient) DO UPDATE
			SET status = 'pending', attempts = 0, requeued = false, next_attempt_at = now(), last_error = '', updated_at = now()`,
			notice.OrgID, string(notice.Event), notice.GraceStart, recipient); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// UsedUp reads the balance as the plan budget gate does.
func (n *CreditNoticeStore) UsedUp(ctx context.Context, orgID string) (bool, error) {
	return planbudget.CreditUsedUp(ctx, n.db, orgID)
}

func (n *CreditNoticeStore) GraceOn(ctx context.Context, orgID string, graceStart time.Time) (bool, error) {
	var on bool
	err := n.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM credit_zero_orgs WHERE org_id = $1 AND since = $2)`, orgID, graceStart).Scan(&on)
	return on, err
}

// ClaimNext marks the next due delivery as sending, counting the attempt, so no other replica or
// restart takes it: from here it is finished by Sent, Retry, GiveUp or Skip, or it is lost to a crash.
func (n *CreditNoticeStore) ClaimNext(ctx context.Context) (creditnotice.Delivery, bool, error) {
	var d creditnotice.Delivery
	var event string
	var details []byte
	err := n.db.QueryRowContext(ctx, `
		WITH due AS (
			SELECT org_id, event, grace_start, recipient FROM credit_notice_deliveries
			WHERE status = 'pending' AND next_attempt_at <= now()
			ORDER BY next_attempt_at, org_id, recipient
			LIMIT 1 FOR UPDATE SKIP LOCKED),
		claimed AS (
			UPDATE credit_notice_deliveries d SET status = 'sending', attempts = d.attempts + 1, updated_at = now()
			FROM due WHERE d.org_id = due.org_id AND d.event = due.event AND d.grace_start = due.grace_start AND d.recipient = due.recipient
			RETURNING d.org_id, d.event, d.grace_start, d.recipient, d.attempts)
		SELECT c.org_id, c.event, c.grace_start, c.recipient, c.attempts, e.details, e.created_at
		FROM claimed c JOIN credit_notice_events e ON e.org_id = c.org_id AND e.event = c.event AND e.grace_start = c.grace_start`).
		Scan(&d.OrgID, &event, &d.GraceStart, &d.Recipient, &d.Attempts, &details, &d.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	d.Event, d.GraceStart = creditnotice.Event(event), d.GraceStart.UTC()
	if err := json.Unmarshal(details, &d.Details); err != nil {
		return d, false, fmt.Errorf("details of the %s notice: %w", event, err)
	}
	return d, true, nil
}

// EmptyNotices lists events of the last two weeks that were recorded with nobody to tell.
func (n *CreditNoticeStore) EmptyNotices(ctx context.Context) ([]creditnotice.Notice, error) {
	rows, err := n.db.QueryContext(ctx, `
		SELECT e.org_id, e.event, e.grace_start, e.details, e.created_at FROM credit_notice_events e
		WHERE e.created_at > now() - interval '14 days'
		  AND NOT EXISTS (SELECT 1 FROM credit_notice_deliveries d WHERE d.org_id = e.org_id AND d.event = e.event AND d.grace_start = e.grace_start)
		ORDER BY e.created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var empty []creditnotice.Notice
	for rows.Next() {
		var notice creditnotice.Notice
		var event string
		var details []byte
		if err := rows.Scan(&notice.OrgID, &event, &notice.GraceStart, &details, &notice.CreatedAt); err != nil {
			return nil, err
		}
		notice.Event, notice.GraceStart = creditnotice.Event(event), notice.GraceStart.UTC()
		if err := json.Unmarshal(details, &notice.Details); err != nil {
			return nil, fmt.Errorf("details of the %s notice: %w", event, err)
		}
		empty = append(empty, notice)
	}
	return empty, rows.Err()
}

// AddRecipients gives an event its deliveries; an address already on it is left alone.
func (n *CreditNoticeStore) AddRecipients(ctx context.Context, notice creditnotice.Notice, recipients []string) error {
	for _, recipient := range recipients {
		if _, err := n.db.ExecContext(ctx, `
			INSERT INTO credit_notice_deliveries (org_id, event, grace_start, recipient, status) VALUES ($1, $2, $3, $4, 'pending')
			ON CONFLICT DO NOTHING`, notice.OrgID, string(notice.Event), notice.GraceStart, recipient); err != nil {
			return err
		}
	}
	return nil
}

// settle writes an outcome. A send's own outcome only lands on a delivery still sending; the one
// exception is "sent", which is true whatever became of the delivery meanwhile.
func (n *CreditNoticeStore) settle(ctx context.Context, d creditnotice.Delivery, status, cause string, retryAt *time.Time) error {
	_, err := n.db.ExecContext(ctx, `
		UPDATE credit_notice_deliveries
		SET status = $5, last_error = $6, updated_at = now(), next_attempt_at = COALESCE($7, next_attempt_at)
		WHERE org_id = $1 AND event = $2 AND grace_start = $3 AND recipient = $4
		  AND (status = 'sending' OR ($5 = 'sent' AND status <> 'sent'))`,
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

// AbandonUnknown settles sends that began and never recorded an outcome. A warning is put back once,
// since the provider's idempotency key makes a second attempt safe; anything else is given up, for
// the same warning twice is worse than a missed one.
func (n *CreditNoticeStore) AbandonUnknown(ctx context.Context, age time.Duration) (requeued, lost int, err error) {
	rows, err := n.db.QueryContext(ctx, `
		UPDATE credit_notice_deliveries
		SET status = CASE WHEN event IN ('grace_started', 'reminder') AND NOT requeued THEN 'pending' ELSE 'failed' END,
		    requeued = requeued OR event IN ('grace_started', 'reminder'),
		    next_attempt_at = now(),
		    last_error = 'no outcome was recorded (the process stopped mid-send)', updated_at = now()
		WHERE status = 'sending' AND updated_at < now() - make_interval(secs => $1)
		RETURNING status`, age.Seconds())
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			return 0, 0, err
		}
		if status == "pending" {
			requeued++
		} else {
			lost++
		}
	}
	return requeued, lost, rows.Err()
}

// PurgeOrphans drops what outlived its org; the deliveries go with their event.
func (n *CreditNoticeStore) PurgeOrphans(ctx context.Context) error {
	_, err := n.db.ExecContext(ctx, `DELETE FROM credit_notice_events e WHERE NOT EXISTS (SELECT 1 FROM orgs o WHERE o.id = e.org_id)`)
	return err
}
