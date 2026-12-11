package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

// migrateTurnLockID orders the pods that migrate at boot (EXC-916). golang-migrate
// waits for its own lock inside a statement, a transaction held open for as long
// as another pod migrates; a CREATE INDEX CONCURRENTLY there waits for that
// transaction, and Postgres ends the pair as a deadlock, leaving the schema dirty.
// A pod waits here instead, asking again between short statements.
const migrateTurnLockID int64 = 0x6168_0acb_916d_0001

// The session-level advisory lock statements every lock here uses.
const (
	tryAdvisoryLockSQL = `SELECT pg_try_advisory_lock($1)`
	advisoryUnlockSQL  = `SELECT pg_advisory_unlock($1)`
)

const (
	migrateTurnPoll = 250 * time.Millisecond
	// migrateTurnWait bounds the wait for another pod's migrations.
	migrateTurnWait = 30 * time.Minute
)

// takeMigrateTurn waits until no other pod migrates and returns what ends this
// pod's turn. The lock is the session's, on a connection held for the turn.
func takeMigrateTurn(ctx context.Context, db *sql.DB) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, migrateTurnWait)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, turnError(err)
	}
	waited := false
	for {
		var got bool
		if err := conn.QueryRowContext(ctx, tryAdvisoryLockSQL, migrateTurnLockID).Scan(&got); err != nil {
			return nil, errors.Join(turnError(err), conn.Close())
		}
		if got {
			return func() { endMigrateTurn(conn) }, nil
		}
		if !waited {
			log.Printf("INFO: another provisioning pod is migrating the platform database; waiting for it")
			waited = true
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(turnError(ctx.Err()), conn.Close())
		case <-time.After(migrateTurnPoll):
		}
	}
}

func turnError(err error) error { return fmt.Errorf("migration turn: %w", err) }

// endMigrateTurn gives the lock back. Close alone would return the session to
// the pool still holding it, so a failed unlock discards the connection.
func endMigrateTurn(conn *sql.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := conn.ExecContext(ctx, advisoryUnlockSQL, migrateTurnLockID); err != nil {
		log.Printf("WARN: migration turn: unlock: %v", err)
		discardConn(conn)
		return
	}
	if err := conn.Close(); err != nil {
		log.Printf("WARN: migration turn: close: %v", err)
	}
}
