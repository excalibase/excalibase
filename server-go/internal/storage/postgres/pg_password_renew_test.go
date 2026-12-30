//go:build integration

package postgres

import (
	"context"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func renewProbe(t *testing.T) (*Store, context.Context) {
	t.Helper()
	store := testStore(t)
	ctx := uncheckedCtx()
	err := store.CreateUser(ctx, &domain.User{ID: "u-renew", Username: "renew", Email: "renew@example.test",
		PasswordHash: "old-hash", Role: "user", Active: true})
	if err != nil {
		t.Fatal(err)
	}
	return store, ctx
}

func storedUser(t *testing.T, store *Store) *domain.User {
	t.Helper()
	user, err := store.FindUserByID(uncheckedCtx(), "u-renew")
	if err != nil || user == nil {
		t.Fatalf("read user: %v %v", user, err)
	}
	return user
}

func TestRenewPasswordHashWritesOnlyOverTheHashThatWasRead(t *testing.T) {
	store, ctx := renewProbe(t)
	before := storedUser(t, store)

	if err := store.RenewPasswordHash(ctx, "u-renew", "old-hash", "new-hash"); err != nil {
		t.Fatal(err)
	}
	after := storedUser(t, store)
	if after.PasswordHash != "new-hash" || after.CredentialGeneration != before.CredentialGeneration {
		t.Fatalf("hash %q, generation %d was %d: a renewal must end no session", after.PasswordHash, after.CredentialGeneration, before.CredentialGeneration)
	}
	for name, try := range map[string][2]string{"a stale read": {"u-renew", "old-hash"}, "no such account": {"nobody", "new-hash"}, "empty": {"", ""}} {
		if err := store.RenewPasswordHash(ctx, try[0], try[1], "stale-write"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if got := storedUser(t, store).PasswordHash; got != "new-hash" {
		t.Fatalf("overwritten with %q", got)
	}
}

func TestAPasswordChangeAtTheSameMomentWinsOverARenewal(t *testing.T) {
	store, ctx := renewProbe(t)
	for round := range 25 {
		if err := store.UpdateUserPassword(ctx, "renew", "old-hash"); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := store.RenewPasswordHash(ctx, "u-renew", "old-hash", "renewed-old-password"); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := store.UpdateUserPassword(ctx, "renew", "changed-password"); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		if got := storedUser(t, store).PasswordHash; got != "changed-password" {
			t.Fatalf("round %d: the old password came back: %q", round, got)
		}
	}
}

func TestRenewPasswordHashOnAReadOnlyDatabaseSaysSoAndChangesNothing(t *testing.T) {
	store, ctx := renewProbe(t)
	store.db.SetMaxOpenConns(1)
	if _, err := store.db.ExecContext(ctx, `SET default_transaction_read_only = on`); err != nil {
		t.Fatal(err)
	}
	if err := store.RenewPasswordHash(ctx, "u-renew", "old-hash", "new-hash"); err == nil {
		t.Fatal("a write on a read-only database reported success")
	}
	if got := storedUser(t, store).PasswordHash; got != "old-hash" {
		t.Fatalf("stored %q", got)
	}
}
