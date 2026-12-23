package storagesvc

import (
	"context"
	"log"
	"time"

	tusd "github.com/tus/tusd/v2/pkg/handler"
)

// UploadLeases is a BucketStore that can hold a lease across replicas. A lease
// lapses on its own if its holder stops renewing it, and holds no database
// connection in between, so a slow client's request costs none.
type UploadLeases interface {
	// AcquireUploadLease takes the lease named key for holder unless another
	// holder's is still running.
	AcquireUploadLease(ctx context.Context, key, holder string, ttl time.Duration) (bool, error)
	// RenewUploadLease extends holder's lease; false means it is no longer held.
	RenewUploadLease(ctx context.Context, key, holder string, ttl time.Duration) (bool, error)
	ReleaseUploadLease(ctx context.Context, key, holder string) error
}

const (
	uploadLeaseTTL   = 30 * time.Second
	uploadLeaseRenew = 5 * time.Second
	uploadLeasePoll  = 250 * time.Millisecond
)

// uploadLocker lets one request at a time work on an upload. The in-process
// lock lets a resuming client interrupt its own stalled request on the same
// replica; the lease keeps the other replicas out.
type uploadLocker struct {
	local  tusd.Locker
	leases UploadLeases // nil: one replica
}

func newUploadLocker(local interface {
	NewLock(string) (tusd.Lock, error)
}, leases UploadLeases) tusd.Locker {
	return &uploadLocker{local: local, leases: leases}
}

type uploadLock struct {
	local  tusd.Lock
	leases UploadLeases
	id     string
	holder string
	stop   chan struct{}
	done   chan struct{}
}

func (l *uploadLocker) NewLock(id string) (tusd.Lock, error) {
	local, err := l.local.NewLock(id)
	if err != nil || l.leases == nil {
		return local, err
	}
	holder, err := randomID("lease")
	if err != nil {
		return nil, err
	}
	return &uploadLock{local: local, leases: l.leases, id: id, holder: holder}, nil
}

func (l *uploadLock) Lock(ctx context.Context, requestRelease func()) error {
	if err := l.local.Lock(ctx, requestRelease); err != nil {
		return err
	}
	for {
		got, err := l.leases.AcquireUploadLease(ctx, l.id, l.holder, uploadLeaseTTL)
		if got && err == nil {
			break
		}
		if err == nil {
			select {
			case <-time.After(uploadLeasePoll):
				continue
			case <-ctx.Done():
				err = tusd.ErrLockTimeout
			}
		}
		if unlockErr := l.local.Unlock(); unlockErr != nil {
			log.Printf("storage resumable upload: unlock: %v", unlockErr)
		}
		return err
	}
	l.stop, l.done = make(chan struct{}), make(chan struct{})
	go l.keep(context.WithoutCancel(ctx), requestRelease, uploadLeaseRenew, uploadLeaseTTL)
	return nil
}

// keep renews the lease until Unlock. A lease that is lost, or could not be
// renewed before it lapsed, ends the request: another replica may take over.
func (l *uploadLock) keep(ctx context.Context, requestRelease func(), every, ttl time.Duration) {
	defer close(l.done)
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	lapses := time.Now().Add(ttl)
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
		}
		renewCtx, cancel := context.WithTimeout(ctx, every)
		held, err := l.leases.RenewUploadLease(renewCtx, l.id, l.holder, ttl)
		cancel()
		switch {
		case err == nil && held:
			lapses = time.Now().Add(ttl)
		case err == nil || time.Now().Add(every).After(lapses):
			log.Printf("storage resumable upload: lease lost, ending the request: %v", err)
			requestRelease()
			return
		}
	}
}

func (l *uploadLock) Unlock() error {
	if l.stop != nil {
		close(l.stop)
		<-l.done
		ctx, cancel := context.WithTimeout(context.Background(), releaseUploadLeaseTimeout)
		defer cancel()
		if err := l.leases.ReleaseUploadLease(ctx, l.id, l.holder); err != nil {
			// It lapses by itself; until then the next request waits or retries.
			log.Printf("storage resumable upload: release lease: %v", err)
		}
	}
	return l.local.Unlock()
}

const releaseUploadLeaseTimeout = 10 * time.Second
