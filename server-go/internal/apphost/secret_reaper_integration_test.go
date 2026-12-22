//go:build integration

package apphost_test

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// openRealVault runs the platform's own vault on the real Postgres, unsealed.
func openRealVault(t *testing.T) *vault.Vault {
	t.Helper()
	newPGAppStore(t)
	if realVault != nil {
		return realVault
	}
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
	realVault = v
	return v
}

// realVault is opened once: the shared database initializes a vault only once.
var realVault *vault.Vault

// EXC-1105: removing a secret variable removes its vault entry from the real
// store, row and all, and leaves the app's other secret alone.
func TestReapingStoreAgainstRealVaultAndStore(t *testing.T) {
	ensureProjects(t, "proj_itest_reap")
	store := newPGAppStore(t)
	v := openRealVault(t)
	reaping := apphost.ReapingSecrets(store, v, apphost.NewPostgresDeployStore(sharedDB), apphost.NewPostgresReapMarks(sharedDB))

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

	dropVar(t, reaping, app, "S1")

	gone := apphost.AppSecretRef(app.ProjectID, app.ID, "S1").Path
	if _, err := v.Get(gone); err != nil {
		t.Fatalf("the first sight only marks the entry: %v", err)
	}
	later := apphost.NewSecretReaper(v, apphost.NewPostgresReapMarks(sharedDB), apphost.NewPostgresDeployStore(sharedDB), store).
		WithClock(func() time.Time { return time.Now().Add(apphost.ReapGrace + time.Minute) }, func(time.Duration, func()) {})
	later.Reap(app.ProjectID, app.ID, []string{gone})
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

// serve records a deploy of app's current config as succeeded.
func serve(t *testing.T, deploys *apphost.PostgresDeployStore, app *apphost.App, by string) {
	t.Helper()
	d := sampleDeploy(app.ProjectID, app.ID, by)
	d.Config = apphost.ConfigFromApp(app)
	if err := deploys.Create(d); err != nil {
		t.Fatal(err)
	}
	if err := deploys.Finish(d.ID, apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err != nil {
		t.Fatal(err)
	}
}

// EXC-1105: a secret the serving deploy still names stays in the real vault, so a restore can read it;
// once the next deploy succeeds without it the row is gone.
func TestRemovedSecretStaysForTheServingDeployThenLeavesTheRealVault(t *testing.T) {
	ensureProjects(t, "proj_itest_reap2")
	store := newPGAppStore(t)
	deploys := apphost.NewPostgresDeployStore(sharedDB)
	v := openRealVault(t)
	reaping := apphost.ReapingSecrets(store, v, deploys, apphost.NewPostgresReapMarks(sharedDB))

	app := sampleApp("proj_itest_reap2", "app_reap2", "reaper2")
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
	serve(t, deploys, app, "dev-1")

	dropVar(t, reaping, app, "S1")
	path := apphost.AppSecretRef(app.ProjectID, app.ID, "S1").Path
	if got, err := v.Get(path); err != nil || got["value"] != "v-S1" {
		t.Fatalf("the serving deploy names S1: a restore must still read it: %v %v", got, err)
	}

	after, err := reaping.Get(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	serve(t, deploys, after, "dev-2")
	reaper := apphost.NewSecretReaper(v, apphost.NewPostgresReapMarks(sharedDB), deploys, store).WithClock(time.Now, func(time.Duration, func()) {})
	reaper.SweepApp(app.ProjectID, app.ID)
	if rows := vaultRows(t, path); rows != 1 {
		t.Fatalf("the entry waits out its grace: rows=%d", rows)
	}
	reaper.WithClock(func() time.Time { return time.Now().Add(apphost.ReapGrace + time.Minute) }, func(time.Duration, func()) {})
	reaper.SweepApp(app.ProjectID, app.ID)

	if rows := vaultRows(t, path); rows != 0 {
		t.Fatalf("no kept deploy names S1: its vault row must be gone, rows=%d", rows)
	}
	if got, err := v.Get(apphost.AppSecretRef(app.ProjectID, app.ID, "S2").Path); err != nil || got["value"] != "v-S2" {
		t.Fatalf("S2 must stay: %v %v", got, err)
	}
}

// dropVar is the PATCH that removes one variable of app.
func dropVar(t *testing.T, store apphost.Store, app *apphost.App, name string) {
	t.Helper()
	stored, err := store.Get(app.ProjectID, app.ID)
	if err != nil || stored == nil {
		t.Fatalf("get: %v %v", stored, err)
	}
	next := *stored
	next.Env = nil
	for _, e := range stored.Env {
		if e.Name != name {
			next.Env = append(next.Env, e)
		}
	}
	if err := store.Update(&next, stored.Version); err != nil {
		t.Fatal(err)
	}
}

func vaultRows(t *testing.T, path string) int {
	t.Helper()
	var rows int
	if err := sharedDB.QueryRow(`SELECT count(*) FROM vault_secrets WHERE path = $1`, path).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// The mark of a removed secret is a row of the platform's own table, never a vault entry, and it goes with the
// secret and with the app.
func TestReapMarkLivesInTheTableAndGoesWithTheSecretAndTheApp(t *testing.T) {
	ensureProjects(t, "proj_itest_reap3")
	store := newPGAppStore(t)
	v := openRealVault(t)
	marks := apphost.NewPostgresReapMarks(sharedDB)
	app := sampleApp("proj_itest_reap3", "app_reap3", "reaper3")
	app.SetSecretVar("S1")
	app.SetSecretVar("S2")
	if err := store.Create(app, 1); err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, name := range []string{"S1", "S2"} {
		ref := apphost.AppSecretRef(app.ProjectID, app.ID, name)
		paths[name] = ref.Path
		if err := v.Put(ref.Path, map[string]string{ref.Key: "v-" + name}); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := v.List("")
	reaper := apphost.NewSecretReaper(v, marks, apphost.NewPostgresDeployStore(sharedDB), store).
		WithClock(time.Now, func(time.Duration, func()) {})
	dropVar(t, store, app, "S1")
	reaper.Reap(app.ProjectID, app.ID, []string{paths["S1"]})
	reaper.Reap(app.ProjectID, app.ID, []string{paths["S2"]}) // a kept secret is never marked
	if after, _ := v.List(""); len(after) != len(before) {
		t.Fatalf("the vault gained entries: %v -> %v", before, after)
	}
	if got, err := marks.Get(app.ProjectID, app.ID, paths["S1"]); err != nil || got == nil || got.Digest == "" {
		t.Fatalf("S1 must be marked: %v %v", got, err)
	}
	if got, _ := marks.Get(app.ProjectID, app.ID, paths["S2"]); got != nil {
		t.Fatal("S2 is still a variable of the app and must not be marked")
	}
	reaper.WithClock(func() time.Time { return time.Now().Add(apphost.ReapGrace + time.Minute) }, func(time.Duration, func()) {})
	reaper.Reap(app.ProjectID, app.ID, []string{paths["S1"]})
	if got, _ := marks.Get(app.ProjectID, app.ID, paths["S1"]); got != nil || vaultRows(t, paths["S1"]) != 0 {
		t.Fatal("the secret and its mark go together")
	}
	// a mark outlives neither its app
	if err := marks.Put(app.ProjectID, app.ID, paths["S2"], apphost.ReapMark{Since: time.Now(), Salt: "s", Digest: "d"}); err != nil {
		t.Fatal(err)
	}
	if _, err := sharedDB.Exec(`DELETE FROM apps WHERE project_id = $1 AND id = $2`, app.ProjectID, app.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := marks.Get(app.ProjectID, app.ID, paths["S2"]); got != nil {
		t.Fatal("deleting the app must delete its marks")
	}
}
