package schema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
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
//
// A run that did not commit leaves nothing to put back, and its Conn is not
// used again: when ctx is cancelled database/sql rolls the transaction back on
// a goroutine of its own and may close the Conn under its caller, who then
// panics (golang/go#82214). Closing it stays safe.
func (p LockPolicy) ExecPostgresAtomicWithin(ctx context.Context, db *sql.DB, script string, limit time.Duration) (int64, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf(openConnectionFormat, err)
	}
	defer conn.Close()
	named := limit
	if named <= 0 {
		named = serverStatementTimeout(conn)
	}
	settings := p.atomicSettings(script, limit)
	var affected int64
	err = p.runExec(ctx, !setsOwnPostgresLockTimeout(script), PostgresSchemaChangeGuide, isPostgresLockTimeout, func() error {
		var execErr error
		affected, execErr = execInTx(ctx, conn, settings, script, p.beforeCommit)
		return execErr
	})
	var lost *CommitUnknownError
	if errors.As(err, &lost) {
		// The commit was ours and has closed or spoiled conn: give its place back before asking on another.
		_ = conn.Close()
		return affected, p.settleCommit(ctx, db, lost)
	}
	if err != nil {
		return affected, AsStatementTimeout(err, named)
	}
	// The commit was ours, so database/sql has no rollback of its own to run.
	resetAtomicSession(conn)
	return affected, nil
}

// atomicSettings is what the script's transaction sets before the script, for itself only. Each is a SET, which is not
// a query to Postgres, so the script may still begin with SET TRANSACTION ISOLATION LEVEL.
func (p LockPolicy) atomicSettings(script string, limit time.Duration) []string {
	settings := []string{"SET LOCAL standard_conforming_strings = on"}
	if millis, set := p.postgresLockLimit(script); set {
		settings = append(settings, fmt.Sprintf(setLocalLockTimeoutSQL, millis))
	}
	if limit > 0 {
		settings = append(settings, "SET LOCAL statement_timeout = "+timeoutMillis(limit))
	}
	return settings
}

func execInTx(ctx context.Context, conn *sql.Conn, settings []string, script string,
	save func(context.Context, TransactionRef) error) (int64, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf(beginTxFormat, err)
	}
	defer tx.Rollback()
	if err := pgreadonly.Follow(ctx, tx); err != nil {
		return 0, err
	}
	for _, setting := range settings {
		if _, err := tx.ExecContext(ctx, setting); err != nil {
			return 0, fmt.Errorf("prepare the script's transaction: %w", err)
		}
	}
	result, err := tx.ExecContext(ctx, script)
	if err != nil {
		return 0, err
	}
	affected, _ := result.RowsAffected()
	return affected, commitTx(ctx, tx, save)
}

const resetAtomicSessionSQL = "RESET lock_timeout; RESET standard_conforming_strings"

// resetAtomicSession takes off what a committed script set on the session itself, so the pool hands the connection on
// unchanged; a connection that cannot be reset is dropped rather than reused.
func resetAtomicSession(conn *sql.Conn) {
	if _, err := conn.ExecContext(context.Background(), resetAtomicSessionSQL); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
}
