package storage

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrWarmDiskLeased refuses a lease on a disk someone else holds and has not let lapse.
	ErrWarmDiskLeased = errors.New("the database disk is leased to another holder")
	// ErrWarmDiskLeaseLost means the token is no longer the disk's live lease: it lapsed,
	// was released, or a later holder took the disk. The holder must stop touching the disk.
	ErrWarmDiskLeaseLost = errors.New("the database disk lease is no longer held")
)

// WarmDiskLeaseStore keeps one writer per sleeping database disk (EXC-994). Each grant
// gets a token higher than every earlier one for that disk, so a holder that stalled
// past its lease can be told apart from the one that replaced it.
type WarmDiskLeaseStore interface {
	// AcquireWarmDiskLease grants the disk to holder for ttl when no live lease is on it
	// and returns the new token; a live lease, even holder's own, is ErrWarmDiskLeased.
	AcquireWarmDiskLease(ctx context.Context, disk, holder string, ttl time.Duration) (int64, error)
	// RenewWarmDiskLease extends a live lease that holder holds with token.
	RenewWarmDiskLease(ctx context.Context, disk, holder string, token int64, ttl time.Duration) error
	// ReleaseWarmDiskLease ends a live lease that holder holds with token.
	ReleaseWarmDiskLease(ctx context.Context, disk, holder string, token int64) error
	// CheckWarmDiskLease returns how long token stays the disk's live lease, by the
	// database's clock, or ErrWarmDiskLeaseLost.
	CheckWarmDiskLease(ctx context.Context, disk string, token int64) (time.Duration, error)
}
