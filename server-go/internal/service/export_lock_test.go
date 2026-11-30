package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// leaseBook stands for the lifecycle lock pool: a key is held once.
type leaseBook struct {
	mu       sync.Mutex
	held     map[int64]bool
	acquired []int64
	err      error
}

func (b *leaseBook) lock(key int64) storage.LeaderLock { return bookLock{b: b, key: key} }

type bookLock struct {
	b   *leaseBook
	key int64
}

func (l bookLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	l.b.mu.Lock()
	defer l.b.mu.Unlock()
	if l.b.err != nil {
		return nil, false, l.b.err
	}
	if l.b.held[l.key] {
		return nil, false, nil
	}
	if l.b.held == nil {
		l.b.held = map[int64]bool{}
	}
	l.b.held[l.key] = true
	l.b.acquired = append(l.b.acquired, l.key)
	return bookLease{l}, true, nil
}

type bookLease struct{ l bookLock }

func (r bookLease) Release(context.Context) error {
	r.l.b.mu.Lock()
	defer r.l.b.mu.Unlock()
	delete(r.l.b.held, r.l.key)
	return nil
}
func (bookLease) Valid(context.Context) bool { return true }

func TestTheLeaseLockerHoldsOneKeyPerProjectOnTheLifecyclePool(t *testing.T) {
	book := &leaseBook{}
	locker := NewLeaseExportLocker(book.lock)
	release, ok, err := locker.TryLock(context.Background(), "p1")
	if err != nil || !ok {
		t.Fatalf("lock: ok=%v err=%v", ok, err)
	}
	if _, again, _ := locker.TryLock(context.Background(), "p1"); again {
		t.Error("a second lock of the same project was granted")
	}
	if _, other, _ := locker.TryLock(context.Background(), "p2"); !other {
		t.Error("another project was refused")
	}
	release()
	if _, ok, _ := locker.TryLock(context.Background(), "p1"); !ok {
		t.Error("the key stayed held after release")
	}
}

func TestABusyLockPoolIsTooManyExportsNotAnError500(t *testing.T) {
	book := &leaseBook{err: fmt.Errorf("%w: acquire conn: timeout", storage.ErrPoolBusy)}
	_, _, err := NewLeaseExportLocker(book.lock).TryLock(context.Background(), "p1")
	if !errors.Is(err, ErrTooManyExports) {
		t.Fatalf("err = %v, want ErrTooManyExports", err)
	}
}
