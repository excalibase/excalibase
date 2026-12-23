package schema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

// statementTimeoutAdvice is what a customer does when a statement is stopped by
// the time limit.
const statementTimeoutAdvice = "Split it into smaller steps or run it from your own SQL client."

// StatementTimeoutError is a statement the database stopped for running past
// its statement_timeout. It reads as a plain sentence naming the limit and what
// to do; the driver's error stays reachable through Unwrap for callers that
// check the SQLSTATE.
type StatementTimeoutError struct {
	// Limit is the timeout that stopped it; zero when it is not known.
	Limit time.Duration
	err   error
}

func (e *StatementTimeoutError) Error() string {
	limit := "the time limit"
	if e.Limit > 0 {
		limit = DescribeLimit(e.Limit)
	}
	return fmt.Sprintf("This statement ran longer than %s and was stopped. %s", limit, statementTimeoutAdvice)
}

func (e *StatementTimeoutError) Unwrap() error { return e.err }

// isStatementTimeout is Postgres cancelling a statement for statement_timeout:
// 57014 is also a cancel the user asked for, which is not this.
func isStatementTimeout(err error) bool {
	var pgErr *pq.Error
	return errors.As(err, &pgErr) && pgErr.Code == "57014" && strings.Contains(pgErr.Message, "statement timeout")
}

// AsStatementTimeout is err as a StatementTimeoutError when the database
// stopped a statement at limit (zero: not known), and err itself otherwise.
func AsStatementTimeout(err error, limit time.Duration) error {
	var already *StatementTimeoutError
	if err == nil || errors.As(err, &already) || !isStatementTimeout(err) {
		return err
	}
	return &StatementTimeoutError{Limit: limit, err: err}
}

// DescribeLimit words a duration for a customer: "5 minutes", "1 second".
func DescribeLimit(d time.Duration) string {
	unit, count := "second", d.Seconds()
	if d >= time.Minute && d%time.Minute == 0 {
		unit, count = "minute", d.Minutes()
	}
	text := strconv.FormatFloat(count, 'f', -1, 64)
	if count == 1 {
		return text + " " + unit
	}
	return text + " " + unit + "s"
}

// serverStatementTimeout is the statement_timeout the connection runs under,
// zero when it has none or cannot be read.
func serverStatementTimeout(conn *sql.Conn) time.Duration {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var millis sql.NullInt64
	err := conn.QueryRowContext(ctx, "SELECT /* excalibase:platform */ (EXTRACT(EPOCH FROM current_setting('statement_timeout')::interval) * 1000)::bigint").Scan(&millis)
	if err != nil || !millis.Valid {
		return 0
	}
	return time.Duration(millis.Int64) * time.Millisecond
}

// resetStatementTimeout puts back the setting the pool's connections start
// with. A connection that cannot be reset is dropped rather than reused.
func resetStatementTimeout(conn *sql.Conn) {
	if _, err := conn.ExecContext(context.Background(), "RESET statement_timeout"); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
}
