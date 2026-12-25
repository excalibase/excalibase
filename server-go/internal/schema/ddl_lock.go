package schema

import (
	"context"
	"database/sql"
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

	setStatementTimeoutFormat = "set statement timeout: %w"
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
	keepsPartialWork = regexp.MustCompile(`(?i)\b(?:begin|start\s+transaction|commit|end|rollback|abort|savepoint|call|do)\b`)
)

// LockPolicy keeps SQL run from Studio and MCP from queueing behind a lock the
// customer's live traffic holds: a statement waits Timeout for it, is retried
// Retries times with a doubling Backoff, then fails saying the table is busy.
type LockPolicy struct {
	Timeout time.Duration
	Retries int
	Backoff time.Duration
	// askOn opens the pool a lost COMMIT is asked about on; nil asks on the run's own.
	askOn func() (*sql.DB, error)
	// beforeCommit, when set, keeps the TransactionRef somewhere lasting; its error stops the COMMIT.
	beforeCommit func(context.Context, TransactionRef) error
}

// AskingOn is the policy with a pool of its own for asking about a lost COMMIT, closed after the question. lib/pq does
// not end a read when its context ends, so that pool's I/O limit is what bounds the question.
func (p LockPolicy) AskingOn(open func() (*sql.DB, error)) LockPolicy {
	p.askOn = open
	return p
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
		if !retry {
			return result
		}
		if tries > p.Retries {
			result.Error = p.busyMessage(tries)
			return result
		}
		if !sleepBackoff(ctx, p.Backoff<<(tries-1)) {
			result.Error = stoppedMessage(ctx, tries)
			return result
		}
	}
}

// stoppedMessage is what a run reads that ended between two tries: the table may have been free by the next one, so it
// is the stop that is named, not the table.
func stoppedMessage(ctx context.Context, tries int) string {
	return fmt.Sprintf("The run was stopped because %s while it waited to try again for a lock another session holds. "+
		"It was not applied (tries made: %d).", stopReason(ctx), tries)
}

func stopReason(ctx context.Context) string {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, context.DeadlineExceeded):
		return "its time limit was reached"
	case cause == nil, errors.Is(cause, context.Canceled):
		return "the request was cancelled"
	default:
		// A cause of our own is worded for the log, not for the customer.
		return "the service stopped it"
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
		// A timer picked over a call that ended must not start another try.
		return ctx.Err() == nil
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
