package schema

import (
	"context"
	"database/sql"
	"fmt"
)

// LockBusyError is a schema change a lock timeout stopped. Message says the
// table is busy (or, when it was not retried, is the database's own), and
// Guide explains how to change the schema without waiting on locks.
type LockBusyError struct {
	Message string
	Guide   string
	err     error
}

func (e *LockBusyError) Error() string { return e.Message + " Guide: " + e.Guide }

func (e *LockBusyError) Unwrap() error { return e.err }

// runExec is run for a statement whose failure is an error: a lock timeout
// becomes a LockBusyError, any other failure is returned as it is.
func (p LockPolicy) runExec(ctx context.Context, retry bool, guide string, timedOut func(error) bool, attempt func() error) error {
	var last error
	outcome := p.run(ctx, retry, guide, func() QueryResult {
		last = attempt()
		if last == nil {
			return QueryResult{}
		}
		return QueryResult{Error: userMessage(last), lockTimedOut: timedOut(last)}
	})
	if outcome.Guide == "" {
		return last
	}
	return &LockBusyError{Message: outcome.Error, Guide: outcome.Guide, err: last}
}

// retryablePostgresScript is a script a lock timeout leaves wholly unapplied
// and whose wait is ours to set: not CONCURRENTLY (a failed build leaves an
// invalid index), no transaction control or CALL/DO, no lock_timeout of its own.
func retryablePostgresScript(script string) bool {
	return !setsOwnPostgresLockTimeout(script) && !concurrentStatement.MatchString(script) && safeToRunAgain(script)
}

// ExecPostgres runs a script for its effect on a connection of its own, outside
// a transaction block, under the policy: Studio's /ddl and structured routes and
// MCP's apply_migration all come through here. The lock timeout is taken off
// again before the connection returns to the pool.
func (p LockPolicy) ExecPostgres(ctx context.Context, db *sql.DB, script string) (int64, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf(openConnectionFormat, err)
	}
	defer conn.Close()
	if !setsOwnPostgresLockTimeout(script) {
		lock := fmt.Sprintf("SET lock_timeout = %d", p.Timeout.Milliseconds())
		if _, err := conn.ExecContext(ctx, lock); err != nil {
			return 0, fmt.Errorf("set lock timeout: %w", err)
		}
		defer resetLockTimeout(conn)
	}
	var affected int64
	err = p.runExec(ctx, retryablePostgresScript(script), PostgresSchemaChangeGuide, isPostgresLockTimeout, func() error {
		result, err := conn.ExecContext(ctx, script)
		if err != nil {
			return err
		}
		affected, _ = result.RowsAffected()
		return nil
	})
	return affected, err
}

// execDDL runs one statement a structured route built, under the lock policy.
func (i *Introspector) execDDL(ctx context.Context, db *sql.DB, what, statement string) error {
	return i.execSteps(ctx, db, []ddlStep{{sql: statement, what: what}})
}

// execSteps runs each step in order under the lock policy, stopping at the
// first failure. Each step commits on its own, so a retry re-runs only the
// step a lock stopped.
func (i *Introspector) execSteps(ctx context.Context, db *sql.DB, steps []ddlStep) error {
	for _, step := range steps {
		if _, err := i.lockPolicy.ExecPostgres(ctx, db, step.sql); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
	}
	return nil
}

// mysqlLockWaits bounds both MySQL lock waits: lock_wait_timeout for metadata
// locks (DDL) and innodb_lock_wait_timeout for row locks (DML).
func mysqlLockWaits(p LockPolicy) string {
	seconds := lockWaitSeconds(p.Timeout)
	return fmt.Sprintf("SET SESSION lock_wait_timeout = %d, innodb_lock_wait_timeout = %d", seconds, seconds)
}

// boundLockWaits sets the policy's waits on a session the caller discards
// afterwards, unless the script sets its own.
func (m *MySQLCatalog) boundLockWaits(ctx context.Context, conn *sql.Conn, script string) error {
	if setsOwnMySQLLockTimeout(script) {
		return nil
	}
	if _, err := conn.ExecContext(ctx, mysqlLockWaits(m.lockPolicy)); err != nil {
		return fmt.Errorf("set lock wait timeout: %w", err)
	}
	return nil
}

// retryableMySQLScript is one statement whose wait is ours: MySQL commits each
// statement of a script as it runs, so a longer one is never run again.
func retryableMySQLScript(script string) bool {
	return !setsOwnMySQLLockTimeout(script) && len(mysqlStatements(script)) == 1 && safeToRunAgain(script)
}

// exec runs one statement a structured route built, under the lock policy.
func (m *MySQLCatalog) exec(ctx context.Context, db *sql.DB, action, statement string) error {
	if err := m.execLocked(ctx, db, statement); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	return nil
}

// execLocked runs a statement on a session of its own with the policy's lock
// waits; the session is discarded afterwards, so they reach no other caller.
func (m *MySQLCatalog) execLocked(ctx context.Context, db *sql.DB, statement string) error {
	conn, connectionID, err := m.session(ctx, db)
	if err != nil {
		return err
	}
	defer m.release(ctx, db, conn, connectionID)
	if err := m.boundLockWaits(ctx, conn, statement); err != nil {
		return err
	}
	return m.lockPolicy.runExec(ctx, retryableMySQLScript(statement), MySQLSchemaChangeGuide, isMySQLLockTimeout, func() error {
		_, err := conn.ExecContext(ctx, statement)
		return err
	})
}
