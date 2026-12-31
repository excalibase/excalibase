package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/pkg/pgonce/pgoncetest"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// prefer makes this module's lib/pq dial twice for one login when the server has no TLS.
func TestTheVaultsDriverSendsOnce(t *testing.T) {
	for _, sslmode := range []string{"disable", "allow", "prefer"} {
		t.Run(sslmode, func(t *testing.T) { pgoncetest.Check(t, pgoncetest.DSN(sslmode), true, openStore) })
	}
	t.Run("second host", func(t *testing.T) {
		refusing := pgoncetest.Start(t, "")
		refusing.Refuse.Store(true)
		pgoncetest.Check(t, pgoncetest.Behind(refusing), true, openStore)
	})
}

func TestAVaultReadWhoseAnswerIsLostIsStillAnswered(t *testing.T) {
	server := pgoncetest.Start(t, "FROM vault_secrets")
	db, err := openStore(pgoncetest.DSN("disable")(server))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	server.Lose.Store(1)
	secret, err := vault.NewPostgresStore(db).GetSecret("p")
	if err != nil || string(secret) != "7" || server.Seen.Load() != 2 {
		t.Errorf("secret %q, sent %d times, told %v", secret, server.Seen.Load(), err)
	}
}
