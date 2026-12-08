package apphost

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

func TestPublishLock_SerializesOneProjectOnly(t *testing.T) {
	source := locktest.NewSource()
	replicaA, replicaB := NewPublishLock(source.Lock), NewPublishLock(source.Lock)
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	unlock, err := replicaA.Lock(ctx, "proj_one")
	if err != nil {
		t.Fatal(err)
	}
	waiting, cancel := context.WithTimeout(ctx, 2*publishLockPoll)
	defer cancel()
	if _, err := replicaB.Lock(waiting, "proj_one"); err == nil {
		t.Fatal("two publishes of one project held the lock at once")
	}
	other, err := replicaB.Lock(ctx, "proj_two")
	if err != nil {
		t.Fatalf("another project waited: %v", err)
	}
	other()
	unlock()
	next, err := replicaB.Lock(ctx, "proj_one")
	if err != nil {
		t.Fatalf("the lock was not released: %v", err)
	}
	next()
	if source.Holders() != 0 {
		t.Fatalf("%d locks left held", source.Holders())
	}
}
