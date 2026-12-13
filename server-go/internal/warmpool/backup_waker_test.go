package warmpool

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// recordingClusterWaker is the Hibernation's Wake, which marks the route awake when it lands.
type recordingClusterWaker struct {
	woken []string
	err   error
	block bool
}

func (r *recordingClusterWaker) Wake(ctx context.Context, cluster *unstructured.Unstructured) error {
	r.woken = append(r.woken, cluster.GetName())
	if r.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return r.err
}

func newTestBackupWaker(t *testing.T, cluster *unstructured.Unstructured, waker *recordingClusterWaker) *BackupWaker {
	t.Helper()
	clusters := clusterMap{}
	if cluster != nil {
		clusters[cluster.GetNamespace()+"/"+cluster.GetName()] = cluster
	}
	backup, err := NewBackupWaker(clusters, waker, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return backup
}

func TestABackupWakesADatabaseAsleepInThePool(t *testing.T) {
	waker := &recordingClusterWaker{}
	backup := newTestBackupWaker(t, asleepCluster(), waker)
	if err := backup.WakeCluster(context.Background(), testNamespace, testCluster); err != nil {
		t.Fatal(err)
	}
	if len(waker.woken) != 1 || waker.woken[0] != testCluster {
		t.Fatalf("the sleeping database is woken through the pool's wake: %v", waker.woken)
	}
}

// The control of the test above: the same cluster, awake, is left alone, so the wake there is the sleep's doing and not unconditional.
func TestABackupLeavesAnAwakeDatabaseAlone(t *testing.T) {
	waker := &recordingClusterWaker{}
	awake := sourceCluster("abc", true, nil)
	awake.SetNamespace(testNamespace)
	awake.SetName(testCluster)
	if err := newTestBackupWaker(t, awake, waker).WakeCluster(context.Background(), testNamespace, testCluster); err != nil {
		t.Fatal(err)
	}
	if len(waker.woken) != 0 {
		t.Fatalf("an awake database is not woken: %v", waker.woken)
	}
}

func TestABackupLeavesADatabaseOutsideThePoolAlone(t *testing.T) {
	waker := &recordingClusterWaker{}
	plain := asleepCluster()
	plain.SetLabels(nil)
	if err := newTestBackupWaker(t, plain, waker).WakeCluster(context.Background(), testNamespace, testCluster); err != nil {
		t.Fatal(err)
	}
	if len(waker.woken) != 0 {
		t.Fatalf("a paused database that is not the pool's is not woken here: %v", waker.woken)
	}
}

func TestABackupReportsAWakeThatFailed(t *testing.T) {
	waker := &recordingClusterWaker{err: ErrNoRoom}
	err := newTestBackupWaker(t, asleepCluster(), waker).WakeCluster(context.Background(), testNamespace, testCluster)
	if !errors.Is(err, ErrNoRoom) {
		t.Fatalf("the wake's own error comes back: %v", err)
	}
}

func TestABackupStopsWaitingForAWakeThatTakesTooLong(t *testing.T) {
	waker := &recordingClusterWaker{block: true}
	backup, err := NewBackupWaker(clusterMap{testNamespace + "/" + testCluster: asleepCluster()}, waker, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	err = backup.WakeCluster(context.Background(), testNamespace, testCluster)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a wake past its bound is an error: %v", err)
	}
}

func TestABackupRefusesACluserItCannotRead(t *testing.T) {
	waker := &recordingClusterWaker{}
	err := newTestBackupWaker(t, nil, waker).WakeCluster(context.Background(), testNamespace, testCluster)
	if err == nil || len(waker.woken) != 0 {
		t.Fatalf("a cluster that cannot be read is an error, never a skipped wake: %v", err)
	}
}

func TestANewBackupWakerNeedsAllParts(t *testing.T) {
	if _, err := NewBackupWaker(nil, &recordingClusterWaker{}, time.Minute); err == nil {
		t.Error("no clusters accepted")
	}
	if _, err := NewBackupWaker(clusterMap{}, nil, time.Minute); err == nil {
		t.Error("no waker accepted")
	}
	if _, err := NewBackupWaker(clusterMap{}, &recordingClusterWaker{}, 0); err == nil {
		t.Error("no bound accepted")
	}
}
