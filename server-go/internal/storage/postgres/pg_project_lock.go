package postgres

import (
	"context"
	"database/sql/driver"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// projectLockSpace is the first key of the advisory locks that serialise a
// project's uploads across replicas; the hash of the lock's name is the second.
const projectLockSpace = 630

var _ storagesvc.ProjectLocker = (*Store)(nil)

const releaseLockTimeout = 10 * time.Second

// LockProject holds a session advisory lock named key until the returned
// release runs, so the same work on any replica waits for the one before it. The lock lives on a dedicated connection; a release that cannot unlock
// discards that connection, which ends the session and the lock with it.
func (s *Store) LockProject(ctx context.Context, key string) (func(), error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("take lock connection: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1, hashtext($2))`, projectLockSpace, key); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("lock %s: %w", key, err)
	}
	return func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseLockTimeout)
		defer cancel()
		if _, err := conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1, hashtext($2))`, projectLockSpace, key); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}, nil
}
