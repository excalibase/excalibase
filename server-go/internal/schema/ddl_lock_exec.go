package schema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/pgreadonly"
	"github.com/lib/pq"
	"strconv"
	"strings"
	"time"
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

// CommitUnknownError is a COMMIT that got no answer: the database may or may not have applied the transaction.
type CommitUnknownError struct{ Cause error }

func (e *CommitUnknownError) Error() string {
	return "the database did not answer COMMIT: " + e.Cause.Error()
}

func (e *CommitUnknownError) Unwrap() error { return e.Cause }

// SQLSTATE 08007 and 40003: the server cannot say whether the transaction or the statement completed.
const (
	transactionResolutionUnknown = "08007"
	statementCompletionUnknown   = "40003"
)

// commitOutcome is what tx.Commit returned, marked when it leaves the outcome unknown. A commit database/sql never
// sent (the context had ended, or it had rolled the transaction back) and one the server refused applied nothing.
func commitOutcome(err error) error {
	var refusal *pq.Error
	switch {
	case err == nil, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, sql.ErrTxDone), errors.Is(err, pq.ErrInFailedTransaction):
		return err
	case errors.As(err, &refusal) && refusal.Code != transactionResolutionUnknown && refusal.Code != statementCompletionUnknown:
		return err
	}
	return &CommitUnknownError{Cause: err}
}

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
	return p.ExecPostgresWithin(ctx, db, script, 0)
}

// ExecPostgresWithin is ExecPostgres under a statement timeout of its own for
// the run, taken off again with the lock timeout; zero keeps the setting the
// server gives the connection. A statement the timeout stops comes back as a
// StatementTimeoutError naming the limit.
func (p LockPolicy) ExecPostgresWithin(ctx context.Context, db *sql.DB, script string, limit time.Duration) (int64, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf(openConnectionFormat, err)
	}
	defer conn.Close()
	if lock, set := p.postgresLockSetting(script); set {
		if _, err := conn.ExecContext(ctx, lock); err != nil {
			return 0, fmt.Errorf(setLockTimeoutFormat, err)
		}
		defer resetLockTimeout(conn)
	}
	if limit > 0 {
		if _, err := conn.ExecContext(ctx, setStatementTimeoutSQL, timeoutMillis(limit), false); err != nil {
			return 0, fmt.Errorf(setStatementTimeoutFormat, err)
		}
		defer resetStatementTimeout(conn)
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
	return affected, stoppedByTimeout(conn, err, limit)
}

// stoppedByTimeout is err as a StatementTimeoutError when a statement timeout
// stopped the run, naming limit or, when the run set none, the server's own.
func stoppedByTimeout(conn *sql.Conn, err error, limit time.Duration) error {
	if !isStatementTimeout(err) {
		return err
	}
	if limit <= 0 {
		limit = serverStatementTimeout(conn)
	}
	return AsStatementTimeout(err, limit)
}

// setStatementTimeoutSQL sets statement_timeout: for the transaction when the
// second argument is true, for the session otherwise.
const setStatementTimeoutSQL = "SELECT /* excalibase:platform */ set_config('statement_timeout', $1, $2)"

// setLocalLockTimeoutSQL sets lock_timeout for the transaction.
const setLocalLockTimeoutSQL = "SET LOCAL lock_timeout = %d"

// timeoutMillis is limit as statement_timeout takes it, in milliseconds. At
// least one, since Postgres reads 0 as no limit.
func timeoutMillis(limit time.Duration) string {
	return strconv.FormatInt(max(1, limit.Milliseconds()), 10)
}

// postgresLockLimit is the lock_timeout in milliseconds a script runs under,
// unless it sets its own. A concurrent build waits for older transactions under
// lock_timeout and, cut short, leaves an invalid index, so it gets no limit of ours.
func (p LockPolicy) postgresLockLimit(script string) (int64, bool) {
	if setsOwnPostgresLockTimeout(script) {
		return 0, false
	}
	if IsSingleConcurrentStatement(script) {
		return 0, true
	}
	return p.postgresLockMillis(), true
}

// postgresLockSetting is postgresLockLimit as the session-wide SET.
func (p LockPolicy) postgresLockSetting(script string) (string, bool) {
	millis, set := p.postgresLockLimit(script)
	if !set {
		return "", false
	}
	return fmt.Sprintf("SET lock_timeout = %d", millis), true
}

// isSingleConcurrentStatement is a script that is one concurrent index build,
// drop or reindex once comments and strings are set aside: the only kind that
// may run with no lock limit of ours, and one Postgres refuses inside a longer script.
func isSingleConcurrentStatement(script string) bool {
	if reindexOptionsConcurrent(script) {
		return true
	}
	statement := strings.TrimRight(strings.TrimSpace(sqlCommentsAndStrings.ReplaceAllString(script, " ")), "; \t\r\n")
	return concurrentBuild.MatchString(statement) && !strings.Contains(statement, ";")
}

// reindexOptionsConcurrent is REINDEX (CONCURRENTLY [true|on|1], ...) read from
// the raw script: the option must appear once and plain, since a repeated
// option, a quoted value or a comment can make Postgres read it as false.
func reindexOptionsConcurrent(script string) bool {
	match := reindexWithOptions.FindStringSubmatch(script)
	if match == nil {
		return false
	}
	concurrent := 0
	for _, option := range strings.Split(match[1], ",") {
		fields := strings.Fields(strings.ToLower(option))
		if len(fields) == 0 || fields[0] != "concurrently" {
			continue
		}
		concurrent++
		if len(fields) > 2 || (len(fields) == 2 && fields[1] != "true" && fields[1] != "on" && fields[1] != "1") {
			return false
		}
	}
	return concurrent == 1
}

// postgresLockMillis is the policy's wait in whole milliseconds, at least one:
// Postgres reads 0 as no limit.
func (p LockPolicy) postgresLockMillis() int64 { return max(1, p.Timeout.Milliseconds()) }

// writeRow runs one row write in a transaction of its own under the policy's
// lock timeout. A lock timeout rolls the write back whole, so it is tried again.
func (i *Introspector) writeRow(ctx context.Context, db *sql.DB, write func(*sql.Tx) error) error {
	return i.lockPolicy.runExec(ctx, true, PostgresSchemaChangeGuide, isPostgresLockTimeout, func() error {
		return i.lockPolicy.inLockedTx(ctx, db, write)
	})
}

func (p LockPolicy) inLockedTx(ctx context.Context, db *sql.DB, write func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf(beginTxFormat, err)
	}
	defer tx.Rollback()
	if err := pgreadonly.Follow(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(setLocalLockTimeoutSQL, p.postgresLockMillis())); err != nil {
		return fmt.Errorf(setLockTimeoutFormat, err)
	}
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit()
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
// afterwards, unless the statement sets its own.
func (m *MySQLCatalog) boundLockWaits(ctx context.Context, conn *sql.Conn, ownWaits bool) error {
	if ownWaits {
		return nil
	}
	if _, err := conn.ExecContext(ctx, mysqlLockWaits(m.lockPolicy)); err != nil { // NOSONAR: the waits are integers from lockWaitSeconds, no caller text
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
	_, err := m.execOnSession(ctx, db, mysqlExec{
		statement: statement, retry: retryableMySQLScript(statement), ownWaits: setsOwnMySQLLockTimeout(statement),
	})
	return err
}

// execRow runs one row write as execLocked runs a statement. A single
// statement a lock wait stopped applied nothing, so it is tried again.
func (m *MySQLCatalog) execRow(ctx context.Context, db *sql.DB, statement string, args ...any) (sql.Result, error) {
	return m.execOnSession(ctx, db, mysqlExec{statement: statement, args: args, retry: true})
}

// mysqlExec is one statement for execOnSession: whether a lock wait timeout
// may run it again, and whether it sets its own lock waits.
type mysqlExec struct {
	statement string
	args      []any
	retry     bool
	ownWaits  bool
}

func (m *MySQLCatalog) execOnSession(ctx context.Context, db *sql.DB, exec mysqlExec) (sql.Result, error) {
	conn, connectionID, err := m.session(ctx, db)
	if err != nil {
		return nil, err
	}
	defer m.release(ctx, db, conn, connectionID)
	if err := m.boundLockWaits(ctx, conn, exec.ownWaits); err != nil {
		return nil, err
	}
	var result sql.Result
	err = m.lockPolicy.runExec(ctx, exec.retry, MySQLSchemaChangeGuide, isMySQLLockTimeout, func() error {
		var execErr error
		result, execErr = conn.ExecContext(ctx, exec.statement, exec.args...)
		return execErr
	})
	return result, err
}
