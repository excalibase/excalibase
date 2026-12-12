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
// write may take: the lease's time left less leaseMargin. On its own this is a
// check before the act, so it cannot stop a write that stalls past the lease;
// the Writer makes Kubernetes refuse that write through the token it stamps on
// the objects (writer.go).
type LeaseGuard interface {
	Guard(ctx context.Context, lease Lease) (time.Duration, error)
}

// leaseMargin is the part of a lease no write may use, so a write bounded by the
// lease's time left ends before another holder can be granted the disk.
const leaseMargin = 2 * time.Second

// Fence hands out disk leases from the platform database (EXC-994).
type Fence struct {
	store storage.WarmDiskLeaseStore
	ttl   time.Duration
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
	return &Fence{store: store, ttl: ttl}, nil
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
func (f *Fence) Guard(ctx context.Context, lease Lease) (time.Duration, error) {
	if lease.Token <= 0 {
		return 0, fmt.Errorf("guard %s: %w", lease.Disk.Key(), storage.ErrWarmDiskLeaseLost)
	}
	left, err := f.store.CheckWarmDiskLease(ctx, lease.Disk.Key(), lease.Token)
	if err != nil {
		return 0, fmt.Errorf("guard %s: %w", lease.Disk.Key(), err)
	}
	if left <= leaseMargin {
		return 0, fmt.Errorf("guard %s: %w: %v left", lease.Disk.Key(), storage.ErrWarmDiskLeaseLost, left)
	}
	return left - leaseMargin, nil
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
