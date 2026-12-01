//go:build integration

package postgres

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

func confirmation(hash, user string) storage.MCPConfirmation {
	return storage.MCPConfirmation{
		TokenHash: []byte(hash), UserID: user, Session: "session-1", Tool: "delete_app",
		Project: "proj-a", TargetID: "web", Expires: time.Now().Add(5 * time.Minute),
	}
}

// EXC-914: a token minted through one replica's store is spent through another's,
// once, however many race for it.
func TestAConfirmationMintedOnOneStoreIsTakenOnceOnAnother(t *testing.T) {
	ctx := context.Background()
	replicaA := testStore(t)
	replicaB, err := New(replicaA.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { replicaB.Close() })
	now := time.Now()
	if err := replicaA.PutMCPConfirmation(ctx, confirmation("hash-1", "user-1"), now, 30, 100); err != nil {
		t.Fatal(err)
	}

	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store := replicaA
			if i%2 == 1 {
				store = replicaB
			}
			if _, ok, err := store.TakeMCPConfirmation(ctx, []byte("hash-1"), "user-1", "session-1"); err == nil && ok {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d takers got one token, want exactly 1", won.Load())
	}
}

func TestATakeFromAnotherCallerLeavesTheTokenForItsOwner(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	if err := store.PutMCPConfirmation(ctx, confirmation("hash-2", "user-1"), time.Now(), 30, 100); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.TakeMCPConfirmation(ctx, []byte("hash-2"), "user-2", "session-1"); ok {
		t.Fatal("another user took the token")
	}
	if _, ok, _ := store.TakeMCPConfirmation(ctx, []byte("hash-2"), "user-1", "session-other"); ok {
		t.Fatal("another connection took the token")
	}
	got, ok, err := store.TakeMCPConfirmation(ctx, []byte("hash-2"), "user-1", "session-1")
	if err != nil || !ok {
		t.Fatalf("the owner lost the token: %v %v", ok, err)
	}
	if got.Tool != "delete_app" || got.Project != "proj-a" || got.TargetID != "web" || got.Expires.IsZero() {
		t.Errorf("the token came back as %+v", got)
	}
}

func TestPutDropsExpiredTokensAndKeepsTheCaps(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	now := time.Now()
	old := confirmation("hash-old", "user-1")
	old.Expires = now.Add(-time.Second)
	if err := store.PutMCPConfirmation(ctx, old, now.Add(-time.Minute), 2, 3); err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"hash-a", "hash-b"} {
		if err := store.PutMCPConfirmation(ctx, confirmation(hash, "user-1"), now, 2, 3); err != nil {
			t.Fatalf("%s: %v", hash, err)
		}
	}
	var rows int
	if err := store.db.QueryRow(`SELECT count(*) FROM mcp_confirmations`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("rows = %d err = %v, the expired token should be gone", rows, err)
	}
	if err := store.PutMCPConfirmation(ctx, confirmation("hash-c", "user-1"), now, 2, 3); err != storage.ErrMCPConfirmUserFull {
		t.Fatalf("third token of one user: %v, want the per-user cap", err)
	}
	if err := store.PutMCPConfirmation(ctx, confirmation("hash-d", "user-2"), now, 2, 3); err != nil {
		t.Fatal(err)
	}
	if err := store.PutMCPConfirmation(ctx, confirmation("hash-e", "user-3"), now, 2, 3); err != storage.ErrMCPConfirmStoreFull {
		t.Fatalf("token over the store cap: %v, want the store cap", err)
	}
}

// The store's total cap holds when two replicas mint at once: both would count
// below it before either inserted, without one lock over the count.
func TestTheTotalCapHoldsAcrossRacingStores(t *testing.T) {
	ctx := context.Background()
	replicaA := testStore(t)
	replicaB, err := New(replicaA.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { replicaB.Close() })
	const total = 5
	var stored atomic.Int32
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store := replicaA
			if i%2 == 1 {
				store = replicaB
			}
			token := confirmation(fmt.Sprintf("race-%d", i), fmt.Sprintf("user-%d", i))
			if store.PutMCPConfirmation(ctx, token, time.Now(), 30, total) == nil {
				stored.Add(1)
			}
		}()
	}
	wg.Wait()
	var rows int
	if err := replicaA.db.QueryRow(`SELECT count(*) FROM mcp_confirmations`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != total || stored.Load() != total {
		t.Fatalf("%d rows, %d accepted; the cap is %d", rows, stored.Load(), total)
	}
}
