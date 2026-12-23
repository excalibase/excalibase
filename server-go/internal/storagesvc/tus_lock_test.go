package storagesvc

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	tusd "github.com/tus/tusd/v2/pkg/handler"
	"github.com/tus/tusd/v2/pkg/memorylocker"
)

type leaseStub struct {
	got, held  bool
	acquireErr error
	renewErr   error
	releaseErr error
	released   atomic.Int32
}

func (s *leaseStub) AcquireUploadLease(context.Context, string, string, time.Duration) (bool, error) {
	return s.got, s.acquireErr
}

func (s *leaseStub) RenewUploadLease(context.Context, string, string, time.Duration) (bool, error) {
	return s.held, s.renewErr
}

func (s *leaseStub) ReleaseUploadLease(context.Context, string, string) error {
	s.released.Add(1)
	return s.releaseErr
}

func newTestLock(t *testing.T, locker tusd.Locker) tusd.Lock {
	t.Helper()
	lock, err := locker.NewLock("upload")
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

func TestUploadLock_HeldElsewhereTimesOutAndFreesTheLocalLock(t *testing.T) {
	leases := &leaseStub{}
	locker := newUploadLocker(memorylocker.New(), leases)
	for range 2 { // the second round would hang on a local lock left behind
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		err := newTestLock(t, locker).Lock(ctx, func() {})
		cancel()
		if !errors.Is(err, tusd.ErrLockTimeout) {
			t.Fatalf("lock held elsewhere: %v", err)
		}
	}
}

func TestUploadLock_UnreadableLeaseIsAnError(t *testing.T) {
	down := errors.New("database down")
	err := newTestLock(t, newUploadLocker(memorylocker.New(), &leaseStub{acquireErr: down})).Lock(context.Background(), func() {})
	if !errors.Is(err, down) {
		t.Fatalf("lock: %v", err)
	}
}

func TestUploadLock_ReleasesOnUnlock(t *testing.T) {
	leases := &leaseStub{got: true, releaseErr: errors.New("down")}
	lock := newTestLock(t, newUploadLocker(memorylocker.New(), leases))
	if err := lock.Lock(context.Background(), func() {}); err != nil {
		t.Fatal(err)
	}
	if err := lock.Unlock(); err != nil || leases.released.Load() != 1 {
		t.Fatalf("unlock: %v, released %d", err, leases.released.Load())
	}
}

// The request ends once the lease is lost, or cannot be renewed before it lapses.
func TestUploadLock_LostLeaseEndsTheRequest(t *testing.T) {
	for name, leases := range map[string]*leaseStub{
		"taken over":  {held: false},
		"unreachable": {renewErr: errors.New("down")},
	} {
		t.Run(name, func(t *testing.T) {
			lock := &uploadLock{leases: leases, stop: make(chan struct{}), done: make(chan struct{})}
			ended := make(chan struct{})
			go lock.keep(context.Background(), func() { close(ended) }, 10*time.Millisecond, 40*time.Millisecond)
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				t.Fatal("the request was not ended")
			}
		})
	}
}

func TestUploadLock_HeldLeaseKeepsTheRequest(t *testing.T) {
	lock := &uploadLock{leases: &leaseStub{held: true}, stop: make(chan struct{}), done: make(chan struct{})}
	go lock.keep(context.Background(), func() { t.Error("the request was ended") }, 10*time.Millisecond, 40*time.Millisecond)
	time.Sleep(150 * time.Millisecond)
	close(lock.stop)
	<-lock.done
}
