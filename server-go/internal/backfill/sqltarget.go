package backfill

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgreadonly"
	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

const (
	postgresLockNotAvailable = "55P03"
	mysqlLockWaitTimeout     = 1205
	// What a caller is told when the database could not be reached; the cause is logged.
	unreachable = "the project's database could not be reached"
)

// SQLTarget runs a Plan against a customer database. Every call takes its
// own connection and, for a write, its own transaction with the lock wait
// bounded, so a backfill never holds a lock between batches.
type SQLTarget struct {
	// Open hands out the project's pool for each call, so a pool replaced
	// after a credential rotation is never held across batches.
	Open        func(context.Context) (*sql.DB, error)
	Plan        Plan
	LockTimeout time.Duration
}

// KeyRange reads the first and last key.
func (t SQLTarget) KeyRange(ctx context.Context) (string, string, bool, error) {
	db, err := t.Open(ctx)
	if err != nil {
		return "", "", false, t.refine(err)
	}
	first, foundFirst, err := t.edgeKey(ctx, db, "ASC")
	if err != nil || !foundFirst {
		return "", "", false, t.refine(err)
	}
	last, _, err := t.edgeKey(ctx, db, "DESC")
	return first, last, err == nil, t.refine(err)
}

// edgeKey is the smallest or largest key, read as text. It orders and limits
// rather than using min/max, which uuid has none of.
func (t SQLTarget) edgeKey(ctx context.Context, db *sql.DB, direction string) (string, bool, error) {
	key := t.Plan.quote(t.Plan.Key)
	var edge sql.NullString
	err := db.QueryRowContext(ctx, fmt.Sprintf("SELECT %s FROM %s ORDER BY %s %s LIMIT 1", t.asText(key)+textAlias, t.Plan.table(), key, direction)).Scan(&edge) // NOSONAR: identifiers are quoted by the plan, values are bound
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return edge.String, edge.Valid, err
}

func (t SQLTarget) asText(key string) string {
	if t.Plan.Dialect == MySQL {
		return "CAST(" + key + " AS CHAR)"
	}
	return key + "::text"
}

// textAlias names the text output column so ORDER BY the real key cannot be
// read as ORDER BY the output (Postgres prefers the output name on a clash).
const textAlias = " AS excalibase_key_text"

// NextBound finds the key a batch ends at.
func (t SQLTarget) NextBound(ctx context.Context, last string, hasLast bool, end string) (string, bool, error) {
	db, err := t.Open(ctx)
	if err != nil {
		return "", false, t.refine(err)
	}
	var bound sql.NullString
	err = db.QueryRowContext(ctx, t.boundSQL(hasLast), t.args(last, hasLast, end)...).Scan(&bound) // NOSONAR: identifiers are quoted by the plan, values are bound
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, t.refine(err)
	}
	return bound.String, bound.Valid, nil
}

func (t SQLTarget) boundSQL(hasLast bool) string {
	key := t.Plan.quote(t.Plan.Key)
	return fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY %s LIMIT 1 OFFSET %d",
		t.asText(key)+textAlias, t.Plan.table(), t.Plan.keyRange(hasLast), key, t.Plan.BatchSize-1)
}

// Apply runs the statement over (last, bound] in one transaction on its own
// connection. The session is set up so the statement reads as the scanner
// read it, and put back before the connection returns to the pool.
func (t SQLTarget) Apply(ctx context.Context, last string, hasLast bool, bound string) (int64, error) {
	db, err := t.Open(ctx)
	if err != nil {
		return 0, t.refine(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, t.refine(err)
	}
	defer conn.Close()
	restore, err := t.pinSession(ctx, conn)
	if err != nil {
		return 0, t.refine(err)
	}
	defer restore()
	tx, err := conn.BeginTx(t.transactionContext(ctx), nil)
	if err != nil {
		return 0, t.refine(err)
	}
	defer tx.Rollback()
	if t.Plan.Dialect == Postgres {
		if err := pgreadonly.Follow(ctx, tx); err != nil {
			return 0, t.refine(err)
		}
		for _, setting := range []string{
			fmt.Sprintf("SET LOCAL lock_timeout = %d", max(1, t.LockTimeout.Milliseconds())),
			"SET LOCAL standard_conforming_strings = on",
		} {
			if _, err := tx.ExecContext(ctx, setting); err != nil {
				return 0, t.refine(err)
			}
		}
	}
	result, err := tx.ExecContext(ctx, t.Plan.UpdateSQL(hasLast), t.args(last, hasLast, bound)...) // NOSONAR: the statement is parsed and rewritten by the plan, values are bound
	if err != nil {
		return 0, t.refine(err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return 0, t.refine(err)
	}
	if err := ctx.Err(); err != nil {
		return 0, t.refine(err)
	}
	return rows, t.refine(tx.Commit())
}

// transactionContext is the context a batch's transaction is begun with. A MySQL batch uses its Conn again after the
// transaction, to put sql_mode back, so database/sql must not roll back on a goroutine of its own when ctx ends: it
// may close the Conn under that statement, which then panics (golang/go#82214). A Postgres batch leaves the Conn
// alone, and keeps ctx so a COMMIT can still be cancelled.
func (t SQLTarget) transactionContext(ctx context.Context) context.Context {
	if t.Plan.Dialect == MySQL {
		return context.WithoutCancel(ctx)
	}
	return ctx
}

// noRestore is what a dialect that needs no session pinning puts back: nothing.
func noRestore() {
	// Postgres sets its options per transaction, so the connection is untouched.
}

// pinSession makes a MySQL connection read double quotes as strings with
// backslash escapes, as the scanner does, and returns what puts the previous
// mode back. The pool already bounds lock waits, so those are left alone.
func (t SQLTarget) pinSession(ctx context.Context, conn *sql.Conn) (func(), error) {
	if t.Plan.Dialect != MySQL {
		return noRestore, nil
	}
	var previous string
	if err := conn.QueryRowContext(ctx, "SELECT @@session.sql_mode").Scan(&previous); err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "SET SESSION sql_mode = ?", withoutQuotingModes(previous)); err != nil {
		return nil, err
	}
	return func() {
		if _, err := conn.ExecContext(context.Background(), "SET SESSION sql_mode = ?", previous); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}, nil
}

// withoutQuotingModes drops the sql_mode flags that change how a quote reads.
func withoutQuotingModes(mode string) string {
	var kept []string
	for _, flag := range strings.Split(mode, ",") {
		if flag = strings.TrimSpace(flag); flag != "" && flag != "ANSI_QUOTES" && flag != "NO_BACKSLASH_ESCAPES" {
			kept = append(kept, flag)
		}
	}
	return strings.Join(kept, ",")
}

func (t SQLTarget) args(last string, hasLast bool, bound string) []any {
	if hasLast {
		return []any{last, bound}
	}
	return []any{bound}
}

// IsLockTimeout is the database giving up waiting for a lock.
func (t SQLTarget) IsLockTimeout(err error) bool {
	var pgError *pq.Error
	if errors.As(err, &pgError) {
		return pgError.Code == postgresLockNotAvailable
	}
	var myError *mysql.MySQLError
	return errors.As(err, &myError) && myError.Number == mysqlLockWaitTimeout
}

// refine keeps what the database said about the user's own statement and
// hides anything else, such as connection detail; the cause is logged.
func (t SQLTarget) refine(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var pgError *pq.Error
	if errors.As(err, &pgError) && statementClass(string(pgError.Code)) {
		return reportedError{pgError.Message, err}
	}
	var myError *mysql.MySQLError
	if errors.As(err, &myError) && statementNumbers[myError.Number] {
		return reportedError{myError.Message, err}
	}
	log.Printf("backfill: %v", err)
	return reportedError{unreachable, err}
}

// reportedError reads as the message that is safe to show, and still unwraps
// to the driver's error so a lock timeout is recognised.
type reportedError struct {
	message string
	cause   error
}

func (e reportedError) Error() string { return e.message }
func (e reportedError) Unwrap() error { return e.cause }

// statementClass says a Postgres error is about the user's own statement
// (data, constraint, syntax, lock, timeout) and not about the connection or
// the account, whose text can carry an address or a user name.
func statementClass(code string) bool {
	switch code {
	case "55P03", "57014":
		return true
	}
	if len(code) < 2 {
		return false
	}
	switch code[:2] {
	case "21", "22", "23", "25", "40", "42", "44":
		return true
	}
	return false
}

// statementNumbers are the MySQL errors that are about the statement itself.
var statementNumbers = map[uint16]bool{
	1048: true, 1054: true, 1062: true, 1064: true, 1146: true, 1205: true, 1213: true, 1264: true,
	1265: true, 1292: true, 1366: true, 1406: true, 1451: true, 1452: true, 1690: true, 3819: true,
}
