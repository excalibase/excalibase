//go:build integration

package vault_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

const secretPath = "projects/p1/credentials/admin"

// replicas opens two vaults on one real Postgres, as two provisioning pods do.
func replicas(t *testing.T) (a, b *vault.Vault, db *sql.DB) {
	t.Helper()
	db = pgstore.New(t).DB()
	open := func() *vault.Vault {
		v, err := vault.NewWithStore(vault.NewPostgresStore(db))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	return open(), open(), db
}

func unsealBoth(t *testing.T, share string, vs ...*vault.Vault) {
	t.Helper()
	for _, v := range vs {
		if _, err := v.Unseal(share); err != nil {
			t.Fatalf("unseal: %v", err)
		}
	}
}

type initOutcome struct {
	v   *vault.Vault
	res *vault.InitResult
	err error
}

// raceInit starts Init on every vault at once and returns the winner and loser.
func raceInit(t *testing.T, round int, vs ...*vault.Vault) (winner, loser initOutcome) {
	t.Helper()
	start := make(chan struct{})
	out := make(chan initOutcome, len(vs))
	for _, v := range vs {
		go func() {
			<-start
			res, err := v.Init(1, 1)
			out <- initOutcome{v, res, err}
		}()
	}
	close(start)
	for range vs {
		o := <-out
		if o.err == nil {
			winner = o
		} else if errors.Is(o.err, vault.ErrAlreadyInit) {
			loser = o
		} else {
			t.Fatalf("round %d: unexpected error %v", round, o.err)
		}
	}
	return winner, loser
}

func TestReplicasBootOnAFreshDBAndExactlyOneInitWins(t *testing.T) {
	a, b, db := replicas(t)
	for round := range 8 {
		resetVault(t, db)
		a.Seal()
		b.Seal()

		winner, loser := raceInit(t, round, a, b)
		if winner.v == nil || loser.v == nil {
			t.Fatalf("round %d: want one winner and one ErrAlreadyInit loser", round)
		}
		if _, err := loser.v.Unseal(winner.res.Shares[0]); err != nil {
			t.Fatalf("round %d: the winner's share must open the loser: %v", round, err)
		}
		requireSigningKey(t, round, a, b)
	}
}

func resetVault(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`DELETE FROM vault_secrets`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM vault_barrier`); err != nil {
		t.Fatal(err)
	}
}

func requireSigningKey(t *testing.T, round int, vs ...*vault.Vault) {
	t.Helper()
	for _, v := range vs {
		if _, err := v.Get("pki/signing/private"); err != nil {
			t.Fatalf("round %d: signing key unreadable: %v", round, err)
		}
	}
}

func TestSecretWrittenOnAIsReadOnB(t *testing.T) {
	a, b, _ := replicas(t)
	res, err := a.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	unsealBoth(t, res.Shares[0], b)
	if err := a.Put(secretPath, map[string]string{"password": "one"}); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Get(secretPath); err != nil || got["password"] != "one" {
		t.Fatalf("B reads %v, %v", got, err)
	}
	if err := a.Put(secretPath, map[string]string{"password": "two"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Get(secretPath); got["password"] != "two" {
		t.Fatalf("B still reads %v after A rewrote it", got)
	}
}

func TestRekeyOnAIsSeenByBAndNothingDecryptsStale(t *testing.T) {
	a, b, _ := replicas(t)
	res, err := a.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	unsealBoth(t, res.Shares[0], b)
	if err := a.Put(secretPath, map[string]string{"password": "before"}); err != nil {
		t.Fatal(err)
	}

	rekeyed, err := a.Rekey(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Put(secretPath, map[string]string{"password": "after"}); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Get(secretPath); err != nil || got["password"] != "after" {
		t.Fatalf("B, unsealed before the rekey, reads %v, %v", got, err)
	}

	b.Seal()
	if _, err := b.Unseal(res.Shares[0]); err == nil {
		t.Fatal("the pre-rekey share must no longer open the vault on B")
	}
	b.ResetUnseal()
	if _, err := b.Unseal(rekeyed.Shares[0]); err != nil {
		t.Fatalf("the new share must open B: %v", err)
	}
	if got, err := b.Get(secretPath); err != nil || got["password"] != "after" {
		t.Fatalf("B reads %v, %v after re-unsealing", got, err)
	}
}

func TestPostgresBarrierReplaceOnlyWinsFromTheBarrierItRead(t *testing.T) {
	db := pgstore.New(t).DB()
	store := vault.NewPostgresStore(db)
	created, err := store.PutBarrierIfAbsent([]byte("one"), []byte(`{}`))
	if err != nil || !created {
		t.Fatalf("first PutBarrierIfAbsent = %v, %v", created, err)
	}
	if created, err = store.PutBarrierIfAbsent([]byte("other"), []byte(`{}`)); err != nil || created {
		t.Fatalf("second PutBarrierIfAbsent = %v, %v; want it refused", created, err)
	}
	if replaced, err := store.ReplaceBarrier([]byte("one"), []byte("two"), []byte(`{}`)); err != nil || !replaced {
		t.Fatalf("replace from the current barrier = %v, %v", replaced, err)
	}
	if replaced, err := store.ReplaceBarrier([]byte("one"), []byte("three"), []byte(`{}`)); err != nil || replaced {
		t.Fatalf("replace from a stale barrier = %v, %v; want it refused", replaced, err)
	}
	if enc, _, _ := store.GetBarrier(); string(enc) != "two" {
		t.Fatalf("barrier = %q, want two", enc)
	}
}
