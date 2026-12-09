package schema

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

// Where a customer reads how to change a schema without holding a lock.
const (
	PostgresSchemaChangeGuide = "https://github.com/excalibase/excalibase/blob/main/docs/schema-changes-postgres.md"
	MySQLSchemaChangeGuide    = "https://github.com/excalibase/excalibase/blob/main/docs/schema-changes-mysql.md"

	mysqlLockWaitTimeoutNumber = 1205

	openConnectionFormat = "open connection: %w"
	setLockTimeoutFormat = "set lock timeout: %w"
	beginTxFormat        = "begin tx: %w"
)

var (
	ownPostgresLockTimeout = regexp.MustCompile(`(?i)\block_timeout\b`)
	concurrentStatement    = regexp.MustCompile(`(?i)\bconcurrently\b`)
	reindexWithOptions     = regexp.MustCompile(`(?is)^\s*reindex\s*\(([^)'"$/*-]*)\)\s*(?:index|table|schema|database|system)\b[^;'"$]*;?\s*$`)
	concurrentBuild        = regexp.MustCompile(`(?is)^\s*(?:(?:create\s+(?:unique\s+)?index|drop\s+index|reindex\s+(?:\([^)]*\)\s*)?(?:index|table|schema|database|system)|refresh\s+materialized\s+view|alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?\S+\s+detach\s+partition\s+\S+)\s+concurrently\b)`)
	sqlCommentsAndStrings  = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:[^']|'')*'`)
	ownMySQLLockTimeout    = regexp.MustCompile(`(?i)\b(?:innodb_)?lock_wait_timeout\b`)
	// A script with its own transaction control or a procedure call may keep
	// part of its work when a later statement times out, or leave its
	// transaction aborted; a false match only means no retry.
	dollarQuoteTag   = regexp.MustCompile(`\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)
	keepsPartialWork = regexp.MustCompile(`(?i)\b(?:begin|start\s+transaction|commit|end|rollback|abort|savepoint|call|do)\b`)
)

// LockPolicy keeps SQL run from Studio and MCP from queueing behind a lock the
// customer's live traffic holds: a statement waits Timeout for it, is retried
// Retries times with a doubling Backoff, then fails saying the table is busy.
type LockPolicy struct {
	Timeout time.Duration
	Retries int
	Backoff time.Duration
}

func DefaultLockPolicy() LockPolicy {
	return LockPolicy{Timeout: 5 * time.Second, Retries: 3, Backoff: 500 * time.Millisecond}
}

// run calls attempt until it does not fail on a lock timeout or the retries
// are spent. A caller that cannot retry safely, or whose statement carries
// its own lock timeout, passes retry=false: the failure then keeps its own
// message and only gains the guide.
func (p LockPolicy) run(ctx context.Context, retry bool, guide string, attempt func() QueryResult) QueryResult {
	tries := 0
	for {
		result := attempt()
		tries++
		if !result.lockTimedOut {
			return result
		}
		result.Guide = guide
		if !retry || tries > p.Retries || !sleepBackoff(ctx, p.Backoff<<(tries-1)) {
			if retry {
				result.Error = p.busyMessage(tries)
			}
			return result
		}
	}
}

func (p LockPolicy) busyMessage(tries int) string {
	return fmt.Sprintf("The table is busy: another session holds a lock this statement needs. "+
		"It waited %s (the lock timeout) on each of %d tries and was not applied. "+
		"Run it again when that session is done or traffic is quieter.", p.Timeout, tries)
}

// sleepBackoff waits d, and says false when the call ended first.
func sleepBackoff(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// isPostgresLockTimeout is a lock_timeout expiring. NOWAIT also raises 55P03,
// but that is the customer's own choice and is left alone.
func isPostgresLockTimeout(err error) bool {
	var refusal *pq.Error
	return errors.As(err, &refusal) && refusal.Code == "55P03" && strings.Contains(refusal.Message, "lock timeout")
}

func isMySQLLockTimeout(err error) bool {
	var refusal *mysql.MySQLError
	return errors.As(err, &refusal) && refusal.Number == mysqlLockWaitTimeoutNumber
}

// setsOwnPostgresLockTimeout is a statement that mentions lock_timeout: its
// author chose the wait, so ours is not applied.
func setsOwnPostgresLockTimeout(query string) bool { return ownPostgresLockTimeout.MatchString(query) }

// safeToRunAgain is a script a lock timeout leaves wholly unapplied.
func safeToRunAgain(script string) bool { return !keepsPartialWork.MatchString(script) }

func setsOwnMySQLLockTimeout(query string) bool { return ownMySQLLockTimeout.MatchString(query) }

// lockWaitSeconds is MySQL's lock wait for d: whole seconds, at least one.
func lockWaitSeconds(d time.Duration) int {
	return max(1, int(math.Ceil(d.Seconds())))
}

var transactionControlWord = regexp.MustCompile(`(?i)^(?:begin|start|commit|end|rollback|abort|savepoint|release)\b`)

// HasTransactionControl is a script with a statement of its own that begins, ends or splits a transaction
// (BEGIN, START TRANSACTION, COMMIT, END, ROLLBACK, ABORT, SAVEPOINT, RELEASE). Comments, strings and
// dollar-quoted bodies are set aside, so a CASE ... END or a function body does not count.
func HasTransactionControl(script string) bool {
	bare := stripDollarQuoted(sqlCommentsAndStrings.ReplaceAllString(script, " "))
	for _, statement := range strings.Split(bare, ";") {
		if transactionControlWord.MatchString(strings.TrimSpace(statement)) {
			return true
		}
	}
	return false
}

// stripDollarQuoted blanks every $tag$ ... $tag$ body; an unclosed one runs to the end.
func stripDollarQuoted(script string) string {
	var out strings.Builder
	for {
		open := dollarQuoteTag.FindStringIndex(script)
		if open == nil {
			out.WriteString(script)
			return out.String()
		}
		out.WriteString(script[:open[0]])
		out.WriteString(" ")
		rest := script[open[1]:]
		end := strings.Index(rest, script[open[0]:open[1]])
		if end < 0 {
			return out.String()
		}
		script = rest[end+open[1]-open[0]:]
	}
}
