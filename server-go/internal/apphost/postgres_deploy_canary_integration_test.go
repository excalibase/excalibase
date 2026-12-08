//go:build integration

package apphost_test

import (
	"os"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// canaryDeploy creates a deploy and moves it to canary, as the deploy flow does once the canary takes traffic.
func canaryDeploy(t *testing.T, store *apphost.PostgresDeployStore, projectID, appID, by string) *apphost.Deploy {
	t.Helper()
	deploy := sampleDeploy(projectID, appID, by)
	if err := store.Create(deploy); err != nil {
		t.Fatalf("create deploy: %v", err)
	}
	if err := store.UpdateStatus(deploy.ID, apphost.DeployStatusRolling, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateStatus(deploy.ID, apphost.DeployStatusCanary, "", nil); err != nil {
		t.Fatalf("a rolling deploy must be able to become a canary: %v", err)
	}
	return deploy
}

func deployStatus(t *testing.T, store *apphost.PostgresDeployStore, projectID, appID, id string) *apphost.Deploy {
	t.Helper()
	got, err := store.Get(projectID, appID, id)
	if err != nil || got == nil {
		t.Fatalf("get deploy %s: %v", id, err)
	}
	return got
}

func TestPGDeployStore_ACanaryEndsOnceAndOnlyFromCanary(t *testing.T) {
	ensureProjects(t, "proj_canary_fin")
	app := sampleApp("proj_canary_fin", "app_canary_fin", "storefront")
	if err := newPGAppStore(t).Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	store := apphost.NewPostgresDeployStore(sharedDB)
	deploy := canaryDeploy(t, store, app.ProjectID, app.ID, "dev-1")
	if got := deployStatus(t, store, app.ProjectID, app.ID, deploy.ID); got.Status != apphost.DeployStatusCanary || got.FinishedAt != nil {
		t.Fatalf("status = %q finished %v, want an unfinished canary", got.Status, got.FinishedAt)
	}

	now := time.Now().UTC()
	ended, err := store.FinishCanary(deploy.ID, apphost.DeployStatusSucceeded, "", now, apphost.StatusRunning)
	if err != nil || !ended {
		t.Fatalf("promote: %v, %v", ended, err)
	}
	ended, err = store.FinishCanary(deploy.ID, apphost.DeployStatusAborted, "too late", now, "")
	if err != nil || ended {
		t.Fatalf("an abort after the promote must write nothing: %v, %v", ended, err)
	}
	got := deployStatus(t, store, app.ProjectID, app.ID, deploy.ID)
	if got.Status != apphost.DeployStatusSucceeded || got.FinishedAt == nil {
		t.Errorf("status = %q finished %v, want succeeded", got.Status, got.FinishedAt)
	}
	if _, err := store.FinishCanary(deploy.ID, apphost.DeployStatusFailed, "", now, ""); err == nil {
		t.Error("a canary ends succeeded or aborted, never failed")
	}
}

func TestPGDeployStore_ANewDeployAbortsTheRunningCanary(t *testing.T) {
	ensureProjects(t, "proj_canary_new")
	app := sampleApp("proj_canary_new", "app_canary_new", "storefront")
	if err := newPGAppStore(t).Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	store := apphost.NewPostgresDeployStore(sharedDB)
	canary := canaryDeploy(t, store, app.ProjectID, app.ID, "dev-1")
	next := sampleDeploy(app.ProjectID, app.ID, "dev-2")
	if err := store.Create(next); err != nil {
		t.Fatalf("create the next deploy: %v", err)
	}
	got := deployStatus(t, store, app.ProjectID, app.ID, canary.ID)
	if got.Status != apphost.DeployStatusAborted || got.FinishedAt == nil {
		t.Errorf("the replaced canary is %q finished %v, want aborted", got.Status, got.FinishedAt)
	}
	if ended, err := store.FinishCanary(canary.ID, apphost.DeployStatusSucceeded, "", time.Now(), ""); err != nil || ended {
		t.Errorf("a promote of the replaced canary wrote: %v, %v", ended, err)
	}
	unfinished, err := store.ListUnfinished()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range unfinished {
		if d.ID == canary.ID {
			t.Error("an aborted canary is listed as unfinished")
		}
	}
}

func TestPGDeployStore_ListCanariesReturnsOnlyRunningCanaries(t *testing.T) {
	ensureProjects(t, "proj_canary_list")
	app := sampleApp("proj_canary_list", "app_canary_list", "storefront")
	if err := newPGAppStore(t).Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	store := apphost.NewPostgresDeployStore(sharedDB)
	running := canaryDeploy(t, store, app.ProjectID, app.ID, "dev-1")
	list, err := store.ListCanaries()
	if err != nil {
		t.Fatal(err)
	}
	if !hasDeploy(list, running.ID) {
		t.Fatalf("the running canary %s is not listed", running.ID)
	}
	if _, err := store.FinishCanary(running.ID, apphost.DeployStatusAborted, "", time.Now().UTC(), ""); err != nil {
		t.Fatal(err)
	}
	list, err = store.ListCanaries()
	if err != nil {
		t.Fatal(err)
	}
	if hasDeploy(list, running.ID) {
		t.Error("an aborted canary is still listed")
	}
}

func hasDeploy(list []*apphost.Deploy, id string) bool {
	for _, d := range list {
		if d.ID == id {
			return true
		}
	}
	return false
}

func TestPGDeployStore_RollbackIsRefusedWhileACanaryRuns(t *testing.T) {
	ensureProjects(t, "proj_canary_down")
	app := sampleApp("proj_canary_down", "app_canary_down", "storefront")
	if err := newPGAppStore(t).Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	down, err := os.ReadFile("../storage/postgres/migrations/000174_app_deploy_canary.down.sql")
	if err != nil {
		t.Fatalf("read down migration: %v", err)
	}
	canaryDeploy(t, apphost.NewPostgresDeployStore(sharedDB), app.ProjectID, app.ID, "dev-1")
	tx, err := sharedDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(string(down)); err == nil {
		t.Fatal("rolled back while a canary still takes traffic")
	}
	_ = tx.Rollback()

	tx, err = sharedDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE app_deploys SET status = 'aborted', finished_at = now() WHERE status = 'canary'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(string(down)); err != nil {
		t.Fatalf("rollback with every canary ended: %v", err)
	}
}
