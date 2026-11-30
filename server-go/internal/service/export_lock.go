package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"sync"
)

// ExportLocker keeps one snapshot dump per project across every provisioning
// replica. TryLock reports ok=false when another export holds the key; the
// release func ends the hold.
type ExportLocker interface {
	TryLock(ctx context.Context, key string) (release func(), ok bool, err error)
}

const exportLockPrefix = "snapshot-export:"

// memoryExportLocker holds the keys of one process: right for one replica and
// for tests.
type memoryExportLocker struct {
	mu   sync.Mutex
	held map[string]bool
}

func (l *memoryExportLocker) TryLock(_ context.Context, key string) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held == nil {
		l.held = map[string]bool{}
	}
	if l.held[key] {
		return nil, false, nil
	}
	l.held[key] = true
	return func() {
		l.mu.Lock()
		delete(l.held, key)
		l.mu.Unlock()
	}, true, nil
}

// PostgresExportLocker takes a session advisory lock on the platform database,
// on a connection of its own for the length of the dump. A replica that dies
// drops its connection, and the database drops the lock with it.
type PostgresExportLocker struct{ db *sql.DB }

func NewPostgresExportLocker(db *sql.DB) *PostgresExportLocker {
	return &PostgresExportLocker{db: db}
}

func (l *PostgresExportLocker) TryLock(ctx context.Context, key string) (func(), bool, error) {
	conn, err := l.db.Conn(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("snapshot lock: %w", err)
	}
	name := exportLockPrefix + key
	var got bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", name).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, false, fmt.Errorf("snapshot lock: %w", err)
	}
	if !got {
		_ = conn.Close()
		return nil, false, nil
	}
	return func() { unlockAndClose(conn, name) }, true, nil
}

// unlockAndClose frees the lock; if that fails the connection is destroyed, not
// pooled, because closing it is what frees a lock that is still held.
func unlockAndClose(conn *sql.Conn, name string) {
	var released bool
	err := conn.QueryRowContext(context.Background(), "SELECT pg_advisory_unlock(hashtextextended($1, 0))", name).Scan(&released)
	if err != nil || !released {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	_ = conn.Close()
}
