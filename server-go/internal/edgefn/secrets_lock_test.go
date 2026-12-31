package edgefn

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

func lockSecrets(t *testing.T, projectID string) func() {
	t.Helper()
	unlock, err := LockProjectSecrets(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	return unlock
}

// shareLocks makes the secrets lock hold across the replicas that share source.
func shareLocks(t *testing.T, source func(int64) storage.LeaderLock) {
	t.Helper()
	ShareSecretsLock(source)
	t.Cleanup(func() { ShareSecretsLock(nil) })
}

func TestProjectSecretsLockIsSharedAcrossStores(t *testing.T) {
	first := NewSecretsStore(newFakeVault())
	second := NewSecretsStore(newFakeVault())
	unlock := lockSecrets(t, "proj_p1")
	done := make(chan struct{})
	go func() {
		_ = second.Set("proj_p1", "KEY", "value")
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("a second store wrote while the project's secrets were locked")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the write never ran once the lock was free")
	}
	_ = first
}

func TestFunctionSecretsPathNamesItsProject(t *testing.T) {
	for path, want := range map[string]string{
		"projects/p1/edgefn/secrets":      "p1",
		"projects/p1/edgefn/secrets/":     "",
		"projects/p1/credentials/app":     "",
		"projects/p1/edgefn/secrets/more": "",
		"projects//edgefn/secrets":        "",
		"other/p1/edgefn/secrets":         "",
	} {
		if got, _ := FunctionSecretsProject(path); got != want {
			t.Errorf("%q names %q, want %q", path, got, want)
		}
	}
}

// EXC-914: another replica holds the project's secrets lock in the platform
// database. This replica's own mutex is free, so only the shared lock can make
// the write wait; without it the second write would undo the first.
func TestSecretsWriteWaitsForAnotherReplicasLock(t *testing.T) {
	source := locktest.NewSource()
	shareLocks(t, source.Lock)
	other, got, err := source.Lock(storage.LockKey(secretsLockPrefix, "proj_p1")).Acquire(context.Background())
	if err != nil || !got {
		t.Fatalf("the other replica could not take the lock: %v %v", got, err)
	}
	done := make(chan error, 1)
	go func() { done <- NewSecretsStore(newFakeVault()).Set("proj_p1", "KEY", "value") }()
	select {
	case err := <-done:
		t.Fatalf("a write ran while another replica held the project's secrets: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	_ = other.Release(context.Background())
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the write never ran once the other replica let go")
	}
	if source.Holders() != 0 {
		t.Errorf("%d locks still held after the write", source.Holders())
	}
}

func TestSecretsChangeIsRefusedWhenTheLockStaysHeld(t *testing.T) {
	source := locktest.NewSource()
	shareLocks(t, source.Lock)
	held, _, _ := source.Lock(storage.LockKey(secretsLockPrefix, "proj_p1")).Acquire(context.Background())
	defer func() { _ = held.Release(context.Background()) }()
	previous := secretsLockWait
	secretsLockWait = 40 * time.Millisecond
	t.Cleanup(func() { secretsLockWait = previous })

	vault := newFakeVault()
	err := NewSecretsStore(vault).Set("proj_p1", "KEY", "value")
	if !errors.Is(err, ErrSecretsBusy) {
		t.Fatalf("err = %v, want ErrSecretsBusy", err)
	}
	if len(vault.data) != 0 {
		t.Error("a refused change still wrote")
	}
	// The process's own lock must be free again, or this project is stuck.
	_ = held.Release(context.Background())
	if err := NewSecretsStore(vault).Set("proj_p1", "KEY", "value"); err != nil {
		t.Fatalf("the next change after a refusal: %v", err)
	}
}

func TestSecretsLockOfOneProjectDoesNotHoldAnother(t *testing.T) {
	source := locktest.NewSource()
	shareLocks(t, source.Lock)
	unlock := lockSecrets(t, "proj_p1")
	defer unlock()
	other, err := LockProjectSecrets(context.Background(), "proj_p2")
	if err != nil {
		t.Fatal(err)
	}
	other()
}

// cutLock's question is still at the database when the wait ends.
type cutLock struct{}

func (cutLock) Acquire(ctx context.Context) (storage.LeaderLease, bool, error) {
	<-ctx.Done()
	return nil, false, fmt.Errorf("pg_try_advisory_lock: %w", driver.ErrBadConn)
}

// EXC-1511: a wait that runs out during the question is "busy, retry", not
// "secrets unavailable", and nothing is written.
func TestSecretsChangeIsBusyWhenTheWaitEndsDuringTheQuestion(t *testing.T) {
	shareLocks(t, func(int64) storage.LeaderLock { return cutLock{} })
	previous := secretsLockWait
	secretsLockWait = 40 * time.Millisecond
	t.Cleanup(func() { secretsLockWait = previous })

	vault := newFakeVault()
	err := NewSecretsStore(vault).Set("proj_p1", "KEY", "value")
	if !errors.Is(err, ErrSecretsBusy) || errors.Is(err, ErrSecretsUnavailable) {
		t.Fatalf("err = %v, want ErrSecretsBusy", err)
	}
	if len(vault.data) != 0 {
		t.Error("a refused change still wrote")
	}
}
