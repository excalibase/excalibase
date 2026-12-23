package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
	"k8s.io/client-go/kubernetes/fake"
)

// allHeldStore is a platform store in which every project is held awake.
type allHeldStore struct{ warmPoolStore }

func (allHeldStore) CheckWarmDiskLease(context.Context, string, int64) (time.Duration, error) {
	return time.Minute, nil
}
func (allHeldStore) RenewWarmDiskLease(context.Context, string, string, int64, time.Duration) error {
	return nil
}
func (allHeldStore) AcquireWarmDiskLease(context.Context, string, string, time.Duration) (int64, error) {
	return 1, nil
}
func (allHeldStore) ReleaseWarmDiskLease(context.Context, string, string, int64) error { return nil }
func (allHeldStore) ServerlessHeld(context.Context, string) (bool, error)              { return true, nil }
func (allHeldStore) LogAudit(context.Context, *domain.AuditEntry) error                { return nil }

// The pool the server builds reads the store's holds.
func TestWarmPool_TheBuiltPoolRefusesToSleepAHeldDatabase(t *testing.T) {
	t.Setenv("SERVERLESS_WAKER_INGRESS", "cilium")
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	parts, err := buildWarmPool(warmPoolConfig("k8s"), allHeldStore{}, kube, standingLeader{}, noAfterWake)
	if err != nil {
		t.Fatal(err)
	}
	db := warmpool.Database{ProjectID: "p1", Namespace: "ns", Cluster: "p1-postgres", Pod: "p1-postgres-1", Sold: warmpool.Size{CPUMilli: 500, MemBytes: 512 << 20}}
	if err := parts.pool.SleepWarm(context.Background(), db); !errors.Is(err, warmpool.ErrHeld) {
		t.Fatalf("got %v, want ErrHeld", err)
	}
}
