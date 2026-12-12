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

// LeaseGuard confirms a lease is still the disk's live one. Every step that
// touches a disk calls it right before the write, so a holder that stalled past
// its lease stops instead of racing the holder that replaced it.
type LeaseGuard interface {
	Guard(ctx context.Context, lease Lease) error
}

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
	if ttl < time.Second {
		return nil, errors.New("warmpool: a disk lease must last at least a second")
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

// Guard returns storage.ErrWarmDiskLeaseLost unless lease is still live.
func (f *Fence) Guard(ctx context.Context, lease Lease) error {
	if lease.Token <= 0 {
		return fmt.Errorf("guard %s: %w", lease.Disk.Key(), storage.ErrWarmDiskLeaseLost)
	}
	if err := f.store.CheckWarmDiskLease(ctx, lease.Disk.Key(), lease.Token); err != nil {
		return fmt.Errorf("guard %s: %w", lease.Disk.Key(), err)
	}
	return nil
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
