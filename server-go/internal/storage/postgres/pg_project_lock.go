package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// projectLockSpace is the first key of the advisory locks that serialise a
// project's uploads across replicas; the hash of the lock's name is the second.
const projectLockSpace = 630

var _ storagesvc.ProjectLocker = (*Store)(nil)

const (
	releaseLockTimeout = 10 * time.Second
	// projectLockWait bounds the wait for a slot, a connection and the lock
	// itself. A caller that cannot get all three in this time is told the
	// platform is busy and retries; none waits holding a main-pool connection.
	projectLockWait = 5 * time.Second
)

// projectLockSlots bounds how many project locks this replica holds or waits
// for at once: half the inner lock pool, so these long holds (a confirm spans
// a server-side copy) never starve the other locks that pool serves.
func (s *Store) projectLockSlots() chan struct{} {
	s.projectLockOnce.Do(func() {
		s.projectLocks = make(chan struct{}, max(1, s.innerLockDB.Stats().MaxOpenConnections/2))
	})
	return s.projectLocks
}

// LockProject holds a session advisory lock named key until the returned
// release runs, so the same work on any replica waits for the one before it.
// The lock lives on a connection from the inner lock pool, never the main one:
// the work under it reads the platform database and would otherwise wait on
// connections the locks themselves hold (EXC-914). At most a bounded number of
// locks are held per replica; beyond that, or when the lock is not granted
// within projectLockWait, the error wraps storage.ErrPoolBusy so the caller
// can retry. A release that cannot unlock discards the connection, which ends
// the session and the lock with it.
func (s *Store) LockProject(ctx context.Context, key string) (func(), error) {
	waitCtx, cancel := context.WithTimeout(ctx, projectLockWait)
	defer cancel()
	slots := s.projectLockSlots()
	select {
	case slots <- struct{}{}:
	case <-waitCtx.Done():
		return nil, fmt.Errorf("%w: lock %s: no free lock slot", storage.ErrPoolBusy, key)
	}
	conn, err := s.innerLockDB.Conn(waitCtx)
	if err != nil {
		<-slots
		return nil, fmt.Errorf("%w: lock %s: take connection: %v", storage.ErrPoolBusy, key, err)
	}
	if _, err := conn.ExecContext(waitCtx, `SELECT pg_advisory_lock($1, hashtext($2))`, projectLockSpace, key); err != nil {
		discardConn(conn)
		<-slots
		return nil, fmt.Errorf("%w: lock %s: %v", storage.ErrPoolBusy, key, err)
	}
	return func() {
		defer func() { <-slots }()
		unlockCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), releaseLockTimeout)
		defer stop()
		if _, err := conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1, hashtext($2))`, projectLockSpace, key); err != nil {
			discardConn(conn)
			return
		}
		closeConn(conn)
	}, nil
}
