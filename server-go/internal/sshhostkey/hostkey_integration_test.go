//go:build integration

package sshhostkey_test

import (
	"crypto/rand"
	"database/sql"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshhostkey"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

const deleteHostKeySQL = `DELETE FROM vault_secrets WHERE path = $1`

type outcome struct {
	key sshhostkey.HostKey
	err error
}

// replicas opens two unsealed vaults on one real platform database.
func replicas(t *testing.T) (*sql.DB, *vault.Vault, *vault.Vault) {
	t.Helper()
	db := pgstore.New(t).DB()
	open := func() *vault.Vault {
		v, err := vault.NewWithStore(vault.NewPostgresStore(db))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	a, b := open(), open()
	res, err := a.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []*vault.Vault{a, b} {
		if _, err := v.Unseal(res.Shares[0]); err != nil {
			t.Fatal(err)
		}
	}
	return db, a, b
}

// race starts Ensure on both replicas at once.
func race(a, b *vault.Vault) (outcome, outcome) {
	start := make(chan struct{})
	results := make(chan outcome, 2)
	for _, v := range []*vault.Vault{a, b} {
		go func() {
			<-start
			key, err := sshhostkey.Ensure(v, rand.Reader)
			results <- outcome{key, err}
		}()
	}
	close(start)
	return <-results, <-results
}

// Two control-plane replicas on one real platform database race to create the
// host key; the vault's create-if-absent write lets one win and both serve it.
func TestEnsureOnTwoReplicasOfOneDatabaseStoresOneKey(t *testing.T) {
	db, a, b := replicas(t)
	for round := range 16 {
		if _, err := db.Exec(deleteHostKeySQL, domain.SSHBastionHostKeyPath); err != nil {
			t.Fatal(err)
		}
		first, second := race(a, b)
		if first.err != nil || second.err != nil {
			t.Fatalf("round %d: %v %v", round, first.err, second.err)
		}
		if first.key.Fingerprint() != second.key.Fingerprint() || (first.key.Created() && second.key.Created()) {
			t.Fatalf("round %d: replicas serve %s (created %v) and %s (created %v)", round,
				first.key.Fingerprint(), first.key.Created(), second.key.Fingerprint(), second.key.Created())
		}
		stored, err := sshhostkey.Ensure(a, rand.Reader)
		if err != nil || stored.Fingerprint() != first.key.Fingerprint() || stored.Created() {
			t.Fatalf("round %d: stored %s created=%v %v", round, stored.Fingerprint(), stored.Created(), err)
		}
	}
}
