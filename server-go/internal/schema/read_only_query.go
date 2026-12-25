package schema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"
)

// MaxReadOnlySQL bounds a read-only statement, which travels in a query string.
const MaxReadOnlySQL = 16 << 10

// sideEffectFunctions act outside the transaction that runs them: they signal
// other sessions, write over another connection, touch server files or
// notify listeners, so a read-only transaction does not contain them.
var sideEffectFunctions = regexp.MustCompile(`(?i)"?\b(pg_terminate_backend|pg_cancel_backend|pg_reload_conf|` +
	`pg_rotate_logfile|pg_promote|pg_switch_wal|pg_create_restore_point|pg_notify|dblink\w*|lo_\w+)\b"?\s*\(`)

// quotedText is a string literal, a dollar-quoted body or a comment: text the
// function check must not read as a call.
var quotedText = regexp.MustCompile(`(?s)'(?:[^']|'')*'|\$([A-Za-z_]*)\$.*?\$[A-Za-z_]*\$|--[^\n]*|/\*.*?\*/`)

// sideEffectCall names the first side-effect function the statement calls,
// or "" when it calls none.
func sideEffectCall(query string) string {
	match := sideEffectFunctions.FindStringSubmatch(quotedText.ReplaceAllString(query, " "))
	if match == nil {
		return ""
	}
	return strings.ToLower(match[1])
}

// ExecuteReadOnlyQuery runs one statement in a read-only transaction that is
// always rolled back (EXC-544). The statement is prepared, which refuses a
// second one, so the SQL cannot end the transaction and write in a new one;
// it runs on a connection that is thrown away afterwards, so nothing it set
// on the session (an advisory lock, a setting) outlives the call.
func (i *Introspector) ExecuteReadOnlyQuery(ctx context.Context, db *sql.DB, query string) QueryResult {
	if name := sideEffectCall(query); name != "" {
		return QueryResult{Error: fmt.Sprintf("read-only SQL may not call %s", name)}
	}
	ctx, cancel := i.bounded(ctx)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return QueryResult{Error: userMessage(fmt.Errorf(openConnectionFormat, err))}
	}
	defer discard(conn)
	return i.readOnly(ctx, conn, query)
}

func (i *Introspector) readOnly(ctx context.Context, conn *sql.Conn, query string) QueryResult {
	return i.readOnlyFor(ctx, conn, query, i.statementTimeout)
}

// readOnlyFor is readOnly under its own statement timeout.
func (i *Introspector) readOnlyFor(ctx context.Context, conn *sql.Conn, query string, timeoutFor time.Duration, args ...any) QueryResult {
	tx, err := beginOwnRollback(ctx, conn, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return QueryResult{Error: userMessage(fmt.Errorf(beginTxFormat, err))}
	}
	// Always rolled back: nothing a read-only call runs is ever committed.
	defer tx.Rollback()
	timeout := fmt.Sprintf("SET LOCAL statement_timeout = %d", timeoutFor.Milliseconds())
	if _, err := tx.ExecContext(ctx, timeout); err != nil {
		return QueryResult{Error: userMessage(fmt.Errorf("set timeout: %w", err))}
	}
	statement, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return QueryResult{Error: readOnlyError(AsStatementTimeout(err, timeoutFor))}
	}
	defer statement.Close()
	rows, err := statement.QueryContext(ctx, args...)
	if err != nil {
		return QueryResult{Error: readOnlyError(AsStatementTimeout(err, timeoutFor))}
	}
	return readResult(rows, timeoutFor)
}

// readOnlyTransaction is SQLSTATE read_only_sql_transaction.
const readOnlyTransaction = "25006"

// readOnlyError words a write refused by the read-only transaction for what
// it is: Postgres names the outer statement, so a data-modifying WITH reads
// as "cannot execute SELECT".
func readOnlyError(err error) string {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == readOnlyTransaction {
		return "read-only SQL cannot change data or schema; this statement writes (a data-modifying WITH counts)"
	}
	return userMessage(err)
}

// beginOwnRollback starts a transaction only its caller ends, for a caller that uses conn afterwards: under a
// cancellable context database/sql rolls back on a goroutine of its own and may close the Conn meanwhile, and the
// caller's next use of it panics (golang/go#82214). Statements still take ctx, so they stop when it ends; a caller
// that commits checks ctx first.
func beginOwnRollback(ctx context.Context, conn *sql.Conn, opts *sql.TxOptions) (*sql.Tx, error) {
	return conn.BeginTx(context.WithoutCancel(ctx), opts)
}

// discard closes the connection instead of returning it to the pool.
func discard(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	if err := conn.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
		log.Printf("read-only query: close connection: %v", err)
	}
}
