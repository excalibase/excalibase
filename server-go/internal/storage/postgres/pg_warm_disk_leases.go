package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.WarmDiskLeaseStore = (*Store)(nil)

// The row outlives its lease: a released or lapsed lease keeps its token, so the next
// grant counts on from it and a stale holder's token never matches again.
const acquireWarmDiskLeaseSQL = `INSERT INTO warm_disk_leases (disk, holder, token, expires_at)
VALUES ($1, $2, 1, NOW() + $3 * INTERVAL '1 millisecond')
ON CONFLICT (disk) DO UPDATE SET holder = EXCLUDED.holder, token = warm_disk_leases.token + 1,
    expires_at = EXCLUDED.expires_at, updated_at = NOW()
WHERE warm_disk_leases.expires_at <= NOW()
RETURNING token`

const renewWarmDiskLeaseSQL = `UPDATE warm_disk_leases SET expires_at = NOW() + $4 * INTERVAL '1 millisecond', updated_at = NOW()
WHERE disk = $1 AND holder = $2 AND token = $3 AND expires_at > NOW()`

const releaseWarmDiskLeaseSQL = `UPDATE warm_disk_leases SET expires_at = NOW(), updated_at = NOW()
WHERE disk = $1 AND holder = $2 AND token = $3 AND expires_at > NOW()`

const checkWarmDiskLeaseSQL = `SELECT CEIL(EXTRACT(EPOCH FROM (expires_at - NOW())) * 1000)::bigint
FROM warm_disk_leases WHERE disk = $1 AND token = $2 AND expires_at > NOW()`

// AcquireWarmDiskLease grants the disk when no live lease is on it (EXC-994).
func (s *Store) AcquireWarmDiskLease(ctx context.Context, disk, holder string, ttl time.Duration) (int64, error) {
	if err := validWarmDiskLease(disk, holder, ttl); err != nil {
		return 0, err
	}
	var token int64
	err := s.db.QueryRowContext(ctx, acquireWarmDiskLeaseSQL, disk, holder, ttl.Milliseconds()).Scan(&token)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, storage.ErrWarmDiskLeased
	}
	if err != nil {
		return 0, fmt.Errorf("acquire warm disk lease: %w", err)
	}
	return token, nil
}

// RenewWarmDiskLease extends a live lease held with token.
func (s *Store) RenewWarmDiskLease(ctx context.Context, disk, holder string, token int64, ttl time.Duration) error {
	if err := validWarmDiskLease(disk, holder, ttl); err != nil {
		return err
	}
	return s.changeWarmDiskLease(ctx, "renew", renewWarmDiskLeaseSQL, disk, holder, token, ttl.Milliseconds())
}

// ReleaseWarmDiskLease ends a live lease held with token.
func (s *Store) ReleaseWarmDiskLease(ctx context.Context, disk, holder string, token int64) error {
	if err := validWarmDiskLease(disk, holder, time.Millisecond); err != nil {
		return err
	}
	return s.changeWarmDiskLease(ctx, "release", releaseWarmDiskLeaseSQL, disk, holder, token)
}

// CheckWarmDiskLease returns the time token's lease has left, or ErrWarmDiskLeaseLost.
func (s *Store) CheckWarmDiskLease(ctx context.Context, disk string, token int64) (time.Duration, error) {
	var leftMillis int64
	err := s.db.QueryRowContext(ctx, checkWarmDiskLeaseSQL, disk, token).Scan(&leftMillis)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, storage.ErrWarmDiskLeaseLost
	}
	if err != nil {
		return 0, fmt.Errorf("check warm disk lease: %w", err)
	}
	return time.Duration(leftMillis) * time.Millisecond, nil
}

func (s *Store) changeWarmDiskLease(ctx context.Context, verb, query string, args ...any) error {
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s warm disk lease: %w", verb, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s warm disk lease: %w", verb, err)
	}
	if changed == 0 {
		return storage.ErrWarmDiskLeaseLost
	}
	return nil
}

func validWarmDiskLease(disk, holder string, ttl time.Duration) error {
	if disk == "" || holder == "" {
		return errors.New("warm disk lease: a disk and a holder are both required")
	}
	if ttl < time.Millisecond {
		return errors.New("warm disk lease: the lease must last at least a millisecond")
	}
	return nil
}
