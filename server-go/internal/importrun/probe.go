package importrun

import (
	"context"
	"database/sql"
	"fmt"
)

// TxStatus is what became of a transaction of this database: committed, aborted, in progress, or "" once it is too
// old to be known.
func TxStatus(ctx context.Context, db *sql.DB, txID string) (string, error) {
	var status sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT /* excalibase:platform */ pg_xact_status($1::xid8)", txID).Scan(&status); err != nil {
		return "", fmt.Errorf("read the transaction's status: %w", err)
	}
	return status.String, nil
}

// EndSessions ends the sessions named tag: found by name, never by a process id another session may hold by now.
func EndSessions(ctx context.Context, db *sql.DB, tag string) error {
	if _, err := db.ExecContext(ctx, `SELECT /* excalibase:platform */ pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = $1 AND pid <> pg_backend_pid()`, tag); err != nil {
		return fmt.Errorf("end the sessions of a dead import: %w", err)
	}
	return nil
}
