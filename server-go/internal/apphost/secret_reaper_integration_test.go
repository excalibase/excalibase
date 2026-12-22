//go:build integration

package apphost_test

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// openRealVault runs the platform's own vault on the real Postgres, unsealed.
func openRealVault(t *testing.T) *vault.Vault {
	t.Helper()
	newPGAppStore(t)
	v, err := vault.NewWithStore(vault.NewPostgresStore(sharedDB))
	if err != nil {
		t.Fatal(err)
	}
	res, err := v.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}
	return v
}

// EXC-1105: removing a secret variable removes its vault entry from the real
// store, row and all, and leaves the app's other secret alone.
func TestReapingStoreAgainstRealVaultAndStore(t *testing.T) {
	ensureProjects(t, "proj_itest_reap")
	store := newPGAppStore(t)
	v := openRealVault(t)
	reaping := apphost.ReapingSecrets(store, v)

	app := sampleApp("proj_itest_reap", "app_reap", "reaper")
	app.SetSecretVar("S1")
	app.SetSecretVar("S2")
	if err := reaping.Create(app, 1); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"S1", "S2"} {
		ref := apphost.AppSecretRef(app.ProjectID, app.ID, name)
		if err := v.Put(ref.Path, map[string]string{ref.Key: "v-" + name}); err != nil {
			t.Fatal(err)
		}
	}

	stored, err := reaping.Get(app.ProjectID, app.ID)
	if err != nil || stored == nil {
		t.Fatalf("get: %v %v", stored, err)
	}
	next := *stored
	next.Env = nil
	for _, e := range stored.Env {
		if e.Name != "S1" {
			next.Env = append(next.Env, e)
		}
	}
	if err := reaping.Update(&next, stored.Version); err != nil {
		t.Fatal(err)
	}

	gone := apphost.AppSecretRef(app.ProjectID, app.ID, "S1").Path
	if _, err := v.Get(gone); err == nil {
		t.Fatal("the removed secret S1 can still be read from the vault")
	}
	var rows int
	if err := sharedDB.QueryRow(`SELECT count(*) FROM vault_secrets WHERE path = $1`, gone).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the vault row of S1 must be gone, not hidden: rows=%d err=%v", rows, err)
	}
	kept, err := v.Get(apphost.AppSecretRef(app.ProjectID, app.ID, "S2").Path)
	if err != nil || kept["value"] != "v-S2" {
		t.Fatalf("the kept secret S2 must stay: %v %v", kept, err)
	}
}
