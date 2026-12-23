// Package pgreadonly keeps a transaction the Go driver opened from outranking a read-only database.
package pgreadonly

import (
	"context"
	"database/sql"
	"fmt"
)

// Follow makes a transaction that the Go driver opened READ WRITE read-only again when
// the database says new transactions are read-only. The driver names READ WRITE in its BEGIN, which
// would outrank the setting the platform gives a database whose disk is nearly full (EXC-1046). Neither
// statement takes a snapshot, so a script may still start with SET TRANSACTION READ WRITE.
func Follow(ctx context.Context, tx *sql.Tx) error {
	var fallback string
	if err := tx.QueryRowContext(ctx, "SHOW default_transaction_read_only").Scan(&fallback); err != nil {
		return fmt.Errorf("read the read-only default: %w", err)
	}
	if fallback != "on" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "SET TRANSACTION READ ONLY"); err != nil {
		return fmt.Errorf("follow the read-only default: %w", err)
	}
	return nil
}
