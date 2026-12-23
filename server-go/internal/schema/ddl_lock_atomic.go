package schema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/pgreadonly"
	"time"
)

// ExecPostgresAtomic runs a script as one explicit transaction on a connection of its own, under the policy: a DO
// block or a CALL cannot COMMIT inside it, so a failure rolls back every statement and a lock timeout leaves nothing
// applied, which makes it safe to run again. Strings are read with standard_conforming_strings on whatever the role
// or database default is, so the text a caller scanned is the text Postgres runs.
func (p LockPolicy) ExecPostgresAtomic(ctx context.Context, db *sql.DB, script string) (int64, error) {
	return p.ExecPostgresAtomicWithin(ctx, db, script, 0)
}

// ExecPostgresAtomicWithin is ExecPostgresAtomic under a statement timeout of
// its own, set for the transaction only (SET LOCAL) so it ends with it; zero
// keeps the setting the server gives the connection. A statement the timeout
// stops comes back as a StatementTimeoutError naming the limit.
func (p LockPolicy) ExecPostgresAtomicWithin(ctx context.Context, db *sql.DB, script string, limit time.Duration) (int64, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf(openConnectionFormat, err)
	}
	defer conn.Close()
	defer resetAtomicSession(conn)
	if _, err := conn.ExecContext(ctx, "SET standard_conforming_strings = on"); err != nil {
		return 0, fmt.Errorf("set standard_conforming_strings: %w", err)
	}
	if lock, set := p.postgresLockSetting(script); set {
		if _, err := conn.ExecContext(ctx, lock); err != nil {
			return 0, fmt.Errorf(setLockTimeoutFormat, err)
		}
	}
	var affected int64
	err = p.runExec(ctx, !setsOwnPostgresLockTimeout(script), PostgresSchemaChangeGuide, isPostgresLockTimeout, func() error {
		var execErr error
		affected, execErr = execInTx(ctx, conn, script, limit)
		return execErr
	})
	return affected, stoppedByTimeout(conn, err, limit)
}

func execInTx(ctx context.Context, conn *sql.Conn, script string, limit time.Duration) (int64, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf(beginTxFormat, err)
	}
	defer tx.Rollback()
	if err := pgreadonly.Follow(ctx, tx); err != nil {
		return 0, err
	}
	if limit > 0 {
		if _, err := tx.ExecContext(ctx, setStatementTimeoutSQL, timeoutMillis(limit), true); err != nil {
			return 0, fmt.Errorf(setStatementTimeoutFormat, err)
		}
	}
	result, err := tx.ExecContext(ctx, script)
	if err != nil {
		return 0, err
	}
	affected, _ := result.RowsAffected()
	return affected, tx.Commit()
}

// resetAtomicSession puts back what the connection had before the script, so the pool hands it on unchanged; a
// connection that cannot be reset is dropped rather than reused.
func resetAtomicSession(conn *sql.Conn) {
	if _, err := conn.ExecContext(context.Background(), "RESET lock_timeout; RESET standard_conforming_strings"); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
}
