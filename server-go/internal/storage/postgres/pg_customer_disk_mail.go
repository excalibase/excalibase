package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lib/pq"
)

// CustomerDiskMailLog remembers, across restarts and leader changes, which customer disk and upload
// notices have been mailed.
type CustomerDiskMailLog struct{ store *Store }

func NewCustomerDiskMailLog(store *Store) *CustomerDiskMailLog {
	return &CustomerDiskMailLog{store: store}
}

// Sent says, for each alert id, whether its mail is done.
func (l *CustomerDiskMailLog) Sent(ctx context.Context, alertIDs []string) (map[string]bool, error) {
	sent := map[string]bool{}
	if len(alertIDs) == 0 {
		return sent, nil
	}
	rows, err := l.store.db.QueryContext(ctx, `SELECT alert_id FROM customer_disk_mail_log WHERE alert_id = ANY($1)`, pq.Array(alertIDs))
	if err != nil {
		return nil, fmt.Errorf("read the sent disk notices: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read the sent disk notices: %w", err)
		}
		sent[id] = true
	}
	return sent, rows.Err()
}

// mailClaimPrefix keeps a recipient's claim apart from the alert's own record: the alert's id is the key of a
// notice that is done, `claim:<id>/<recipient>` the key of one mail that is taken.
const mailClaimPrefix = "claim:"

func mailClaimKey(alertID, recipient string) string {
	return mailClaimPrefix + alertID + "/" + recipient
}

// MarkSent records the alert's mail as done.
func (l *CustomerDiskMailLog) MarkSent(ctx context.Context, alertID string) error {
	if _, err := l.store.db.ExecContext(ctx, `INSERT INTO customer_disk_mail_log (alert_id) VALUES ($1) ON CONFLICT (alert_id) DO NOTHING`, alertID); err != nil {
		return fmt.Errorf("record the disk notice %s as sent: %w", alertID, err)
	}
	return nil
}

// Claim takes the right to mail one alert to one recipient. Only the first caller gets it: the insert
// is the claim, so two replicas that both lead cannot both win.
func (l *CustomerDiskMailLog) Claim(ctx context.Context, alertID, recipient string) (bool, error) {
	var key string
	err := l.store.db.QueryRowContext(ctx, `INSERT INTO customer_disk_mail_log (alert_id) VALUES ($1) ON CONFLICT (alert_id) DO NOTHING RETURNING alert_id`, mailClaimKey(alertID, recipient)).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim the disk notice %s: %w", alertID, err)
	}
	return true, nil
}

// Release gives a claim back after a send that failed.
func (l *CustomerDiskMailLog) Release(ctx context.Context, alertID, recipient string) error {
	if _, err := l.store.db.ExecContext(ctx, `DELETE FROM customer_disk_mail_log WHERE alert_id = $1`, mailClaimKey(alertID, recipient)); err != nil {
		return fmt.Errorf("give back the claim on the disk notice %s: %w", alertID, err)
	}
	return nil
}

// Prune drops records older than ninety days. It is called from one place, once an hour, and the
// sent_at index keeps it from reading the whole table.
func (l *CustomerDiskMailLog) Prune(ctx context.Context) error {
	if _, err := l.store.db.ExecContext(ctx, `DELETE FROM customer_disk_mail_log WHERE sent_at < now() - interval '90 days'`); err != nil {
		return fmt.Errorf("prune the sent disk notices: %w", err)
	}
	return nil
}
