package postgres

import (
	"context"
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

// MarkSent records the alert's mail as done, and drops records older than ninety days.
func (l *CustomerDiskMailLog) MarkSent(ctx context.Context, alertID string) error {
	if _, err := l.store.db.ExecContext(ctx, `INSERT INTO customer_disk_mail_log (alert_id) VALUES ($1) ON CONFLICT (alert_id) DO NOTHING`, alertID); err != nil {
		return fmt.Errorf("record the disk notice %s as sent: %w", alertID, err)
	}
	if _, err := l.store.db.ExecContext(ctx, `DELETE FROM customer_disk_mail_log WHERE sent_at < now() - interval '90 days'`); err != nil {
		return fmt.Errorf("prune the sent disk notices: %w", err)
	}
	return nil
}
