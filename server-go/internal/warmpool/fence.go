package warmpool

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Lease is the right to act on one disk: change its pod's fence, size or
// hibernation, or attach it. Token rises with every grant on the disk.
type Lease struct {
	Disk   DiskID
	Holder string
	Token  int64
}

// LeaseGuard confirms a lease is still the disk's live one and returns how long a
// write may take. That budget only bounds when a write is sent: a request the API
// server already accepted is not undone by cancelling it. The fence is the token
// the Writer stamps on the objects, which makes Kubernetes refuse a stale
// holder's write (writer.go); the budget only keeps that case rare.
type LeaseGuard interface {
	Guard(ctx context.Context, lease Lease) (time.Duration, error)
}

// leaseMargin is the part of a lease no write may start in: the slack for the
// write's own trip to the API server before another holder can be granted the disk.
const leaseMargin = 2 * time.Second

// Fence hands out disk leases from the platform database (EXC-994).
type Fence struct {
	store storage.WarmDiskLeaseStore
	ttl   time.Duration
	now   func() time.Time
}

var _ LeaseGuard = (*Fence)(nil)

// NewFence returns a Fence granting leases that last ttl unless renewed.
func NewFence(store storage.WarmDiskLeaseStore, ttl time.Duration) (*Fence, error) {
	if store == nil {
		return nil, errors.New("warmpool: a lease store is required")
	}
	if ttl < 3*leaseMargin {
		return nil, fmt.Errorf("warmpool: a disk lease must last at least %v", 3*leaseMargin)
	}
	return &Fence{store: store, ttl: ttl, now: time.Now}, nil
}

// Take leases the disk to holder, or returns storage.ErrWarmDiskLeased.
func (f *Fence) Take(ctx context.Context, disk DiskID, holder string) (Lease, error) {
	if err := disk.Validate(); err != nil {
		return Lease{}, err
	}
	if holder == "" {
		return Lease{}, errors.New("warmpool: a lease holder is required")
	}
	token, err := f.store.AcquireWarmDiskLease(ctx, disk.Key(), holder, f.ttl)
	if err != nil {
		return Lease{}, fmt.Errorf("lease %s: %w", disk.Key(), err)
	}
	return Lease{Disk: disk, Holder: holder, Token: token}, nil
}

// Guard returns how long a write under lease may take, or
// storage.ErrWarmDiskLeaseLost when the lease is gone or within leaseMargin of lapsing.
// The time left is the database's, measured somewhere inside the check's round
// trip, so the budget is counted from before the check was sent: it ends no
// later than the lease, less the margin, however slow the check was.
func (f *Fence) Guard(ctx context.Context, lease Lease) (time.Duration, error) {
	if lease.Token <= 0 {
		return 0, fmt.Errorf("guard %s: %w", lease.Disk.Key(), storage.ErrWarmDiskLeaseLost)
	}
	sent := f.now()
	left, err := f.store.CheckWarmDiskLease(ctx, lease.Disk.Key(), lease.Token)
	if err != nil {
		return 0, fmt.Errorf("guard %s: %w", lease.Disk.Key(), err)
	}
	budget := left - leaseMargin - f.now().Sub(sent)
	if budget <= 0 {
		return 0, fmt.Errorf("guard %s: %w: %v left", lease.Disk.Key(), storage.ErrWarmDiskLeaseLost, left)
	}
	return budget, nil
}

// Renew extends a live lease by the fence's ttl.
func (f *Fence) Renew(ctx context.Context, lease Lease) error {
	if err := f.store.RenewWarmDiskLease(ctx, lease.Disk.Key(), lease.Holder, lease.Token, f.ttl); err != nil {
		return fmt.Errorf("renew %s: %w", lease.Disk.Key(), err)
	}
	return nil
}

// Release ends a live lease; the next Take on the disk gets a higher token.
func (f *Fence) Release(ctx context.Context, lease Lease) error {
	if err := f.store.ReleaseWarmDiskLease(ctx, lease.Disk.Key(), lease.Holder, lease.Token); err != nil {
		return fmt.Errorf("release %s: %w", lease.Disk.Key(), err)
	}
	return nil
}
