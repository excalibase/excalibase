//go:build integration

package apphost_test

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const staleReason = "your credit is used up, so this cannot start or grow"

func refuseStart(t *testing.T, store *apphost.PostgresAppStore, app *apphost.App) {
	t.Helper()
	failure := &apphost.LifecycleFailure{Operation: "resume", Reason: staleReason, At: time.Now().UTC()}
	if err := store.RecordLifecycleFailure(app.ProjectID, app.ID, failure); err != nil {
		t.Fatal(err)
	}
}

func reasonOf(t *testing.T, store *apphost.PostgresAppStore, app *apphost.App) string {
	t.Helper()
	got, err := store.Get(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LifecycleFailure == nil {
		return ""
	}
	return got.LifecycleFailure.Reason
}

// A deploy that succeeds runs the app, so why an earlier start was refused is no longer true. One that fails
// or is aborted says nothing about it.
func TestPGDeployStore_ASucceededDeployClearsWhyAStartWasRefused(t *testing.T) {
	ensureProjects(t, "proj_reason_done")
	apps, app := createdApp(t, "proj_reason_done", "app_reason_done")
	deploys := apphost.NewPostgresDeployStore(sharedDB)
	for _, end := range []struct{ status, want string }{
		{apphost.DeployStatusFailed, staleReason},
		{apphost.DeployStatusSucceeded, ""},
	} {
		deploy := sampleDeploy(app.ProjectID, app.ID, "dev-"+end.status)
		if err := deploys.Create(deploy); err != nil {
			t.Fatal(err)
		}
		refuseStart(t, apps, app)
		if err := deploys.Finish(deploy.ID, end.status, "", time.Now(), apphost.StatusRunning); err != nil {
			t.Fatal(err)
		}
		if got := reasonOf(t, apps, app); got != end.want {
			t.Errorf("after a %s deploy the app says %q, want %q", end.status, got, end.want)
		}
		// A second finish of the same deploy writes nothing, so a reason recorded since stays.
		refuseStart(t, apps, app)
		if err := deploys.Finish(deploy.ID, apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err != nil {
			t.Fatal(err)
		}
		if got := reasonOf(t, apps, app); got != staleReason {
			t.Errorf("a late finish of an ended deploy cleared the reason: %q", got)
		}
	}
}

func TestPGDeployStore_APromotedCanaryClearsWhyAStartWasRefused(t *testing.T) {
	ensureProjects(t, "proj_reason_canary")
	apps, app := createdApp(t, "proj_reason_canary", "app_reason_canary")
	deploys := apphost.NewPostgresDeployStore(sharedDB)
	for _, end := range []struct{ status, want string }{
		{apphost.DeployStatusAborted, staleReason},
		{apphost.DeployStatusSucceeded, ""},
	} {
		deploy := canaryDeploy(t, deploys, app.ProjectID, app.ID, "can-"+end.status)
		refuseStart(t, apps, app)
		if ended, err := deploys.FinishCanary(deploy.ID, end.status, "", time.Now(), apphost.StatusRunning); err != nil || !ended {
			t.Fatalf("%s: %v, %v", end.status, ended, err)
		}
		if got := reasonOf(t, apps, app); got != end.want {
			t.Errorf("after a %s canary the app says %q, want %q", end.status, got, end.want)
		}
	}
}

// A switch back is a deploy that is already done when it is written.
func TestPGDeployStore_ASwitchBackClearsWhyAStartWasRefused(t *testing.T) {
	ensureProjects(t, "proj_reason_switch")
	apps, app := createdApp(t, "proj_reason_switch", "app_reason_switch")
	deploys := apphost.NewPostgresDeployStore(sharedDB)
	first := sampleDeploy(app.ProjectID, app.ID, "dev-switch")
	if err := deploys.Create(first); err != nil {
		t.Fatal(err)
	}
	if err := deploys.Finish(first.ID, apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err != nil {
		t.Fatal(err)
	}
	refuseStart(t, apps, app)
	stored, err := apps.Get(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	switched := *first
	switched.ID, switched.RedeployOf, switched.Kind = first.ID+"-switch", first.ID, apphost.DeployKindDeploy
	switched.Status, switched.CreatedAt, switched.FinishedAt = apphost.DeployStatusSucceeded, now, &now
	followed := *stored
	record := apphost.SwitchRecord{Entry: &switched, App: &followed, ExpectedVersion: stored.Version}
	if err := deploys.RecordSwitch(record); err != nil {
		t.Fatal(err)
	}
	if got := reasonOf(t, apps, app); got != "" {
		t.Errorf("after a switch back the app says %q", got)
	}
}
