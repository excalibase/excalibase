package storagebudget

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

// EXC-914: two replicas, each with its own Budget, read one cluster. Without a
// shared lock both pass the check before either has allocated and the budget
// is overspent; with it the second looks only after the first has allocated.
func TestTwoReplicasCannotBothTakeTheLastRoom(t *testing.T) {
	source := &fakeSource{capacity: 100 * gi, allocated: k8s.StorageAllocation{TenantBytes: 70 * gi}}
	locks := locktest.NewSource()
	first, second := New(source, 80), New(source, 80)
	first.ShareLock(locks.Lock)
	second.ShareLock(locks.Lock)

	inside, letGo := make(chan struct{}), make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- first.Reserve(context.Background(), 6*gi, "a disk", func() error {
			close(inside)
			<-letGo
			source.add(6 * gi)
			return nil
		})
	}()
	<-inside

	secondDone := make(chan error, 1)
	go func() {
		secondDone <- second.Reserve(context.Background(), 6*gi, "a disk", func() error { source.add(6 * gi); return nil })
	}()
	select {
	case err := <-secondDone:
		t.Fatalf("the second replica decided while the first was still allocating: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(letGo)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; !errors.Is(err, ErrExceeded) {
		t.Fatalf("second replica: %v, want ErrExceeded", err)
	}
	if locks.Holders() != 0 {
		t.Errorf("%d locks still held", locks.Holders())
	}
}

func TestCheckHoldsOnlyForTheLengthOfTheCheck(t *testing.T) {
	locks := locktest.NewSource()
	budget := New(&fakeSource{capacity: 100 * gi}, 80)
	budget.ShareLock(locks.Lock)
	if err := budget.Check(context.Background(), gi, "a disk"); err != nil {
		t.Fatal(err)
	}
	if locks.Holders() != 0 {
		t.Errorf("%d locks still held after a check", locks.Holders())
	}
}

func TestReserveFailsWhenTheSharedLockCannotBeTaken(t *testing.T) {
	locks := locktest.NewSource()
	budget := New(&fakeSource{capacity: 100 * gi}, 80)
	budget.ShareLock(locks.Lock)
	budget.lockWait = 30 * time.Millisecond
	held, _, _ := locks.Lock(budgetLockKey).Acquire(context.Background())
	defer func() { _ = held.Release(context.Background()) }()

	ran := false
	err := budget.Reserve(context.Background(), gi, "a disk", func() error { ran = true; return nil })
	if !errors.Is(err, ErrBudgetBusy) || ran {
		t.Fatalf("err = %v, allocated = %v; want ErrBudgetBusy and no allocation", err, ran)
	}
	_ = held.Release(context.Background())
	if err := budget.Reserve(context.Background(), gi, "a disk", func() error { return nil }); err != nil {
		t.Fatalf("the reserve after a refusal: %v", err)
	}
}
