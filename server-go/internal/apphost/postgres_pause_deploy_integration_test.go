//go:build integration

package apphost_test

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// pausedMidDeploy is an app that runs revision 1 and was paused while revision 2 rolled out (EXC-1595).
func pausedMidDeploy(t *testing.T, project string) (*apphost.PostgresAppStore, *apphost.PostgresDeployStore, *apphost.App, [2]string) {
	t.Helper()
	apps, app := namedApp(t, project, apphost.StatusRunning)
	deploys := apphost.NewPostgresDeployStore(sharedDB)
	var ids [2]string
	for i := range ids {
		deploy := sampleDeploy(project, app.ID, []string{"first", "second"}[i])
		if err := deploys.Create(deploy); err != nil {
			t.Fatal(err)
		}
		ids[i] = deploy.ID
		if i == 0 {
			if err := deploys.Finish(deploy.ID, apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := deploys.UpdateStatus(ids[1], apphost.DeployStatusRolling, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := apps.Stop(project, app.ID, anyStop, apphost.StopByOwner); err != nil {
		t.Fatal(err)
	}
	moveApp(t, apps, app, apphost.StatusStopped)
	moveApp(t, apps, app, apphost.StatusResuming)
	return apps, deploys, app, ids
}

func TestPGAppStore_AStartRecordsTheDeployWhoseCopiesCameUp(t *testing.T) {
	apps, deploys, app, ids := pausedMidDeploy(t, "proj_start_new")
	started, err := apps.Resumed(app.ProjectID, app.ID, ids[1])
	if err != nil || started.Status != apphost.StatusRunning {
		t.Fatalf("start = %+v, %v", started, err)
	}
	if got := deployStatus(t, deploys, app.ProjectID, app.ID, ids[1]); got.Status != apphost.DeployStatusSucceeded || got.Spec.EndedBy != "" || got.FailureReason != "" {
		t.Errorf("the deploy that came up is %s %q %q", got.Status, got.Spec.EndedBy, got.FailureReason)
	}
	wantCurrent(t, deploys, app, ids[1])
}

func TestPGAppStore_AStartThatBringsUpTheEarlierVersionLeavesThePausedDeployEnded(t *testing.T) {
	apps, deploys, app, ids := pausedMidDeploy(t, "proj_start_old")
	// A late report of the ended watch must not take the reason away.
	if err := deploys.UpdateReport(ids[1], &apphost.DeployReport{Stage: "rollout"}); err != nil {
		t.Fatal(err)
	}
	if _, err := apps.Resumed(app.ProjectID, app.ID, ids[0]); err != nil {
		t.Fatal(err)
	}
	if got := deployStatus(t, deploys, app.ProjectID, app.ID, ids[1]); !got.EndedByAppPause() || got.FailureReason == "" {
		t.Errorf("the paused deploy is %s %q %q", got.Status, got.Spec.EndedBy, got.FailureReason)
	}
	wantCurrent(t, deploys, app, ids[0])
}

func wantCurrent(t *testing.T, deploys *apphost.PostgresDeployStore, app *apphost.App, id string) {
	t.Helper()
	current, err := deploys.GetLastSucceeded(app.ProjectID, app.ID)
	if err != nil || current == nil || current.ID != id {
		t.Errorf("the history takes %+v for current, %v; the copies run %s", current, err, id)
	}
}

// The newest deploy failed or was called replaced, and its copies are the ones a start brings up.
func TestPGAppStore_AStartRecordsAServingDeployWhateverItWasCalled(t *testing.T) {
	apps, deploys, app, ids := pausedMidDeploy(t, "proj_start_called")
	for _, was := range []string{apphost.DeployStatusFailed, apphost.DeployStatusSuperseded} {
		if _, err := sharedDB.Exec(`UPDATE app_deploys SET status = $2, failure_reason = 'x' WHERE id = $1`, ids[1], was); err != nil {
			t.Fatal(err)
		}
		moveApp(t, apps, app, apphost.StatusResuming)
		if _, err := apps.Resumed(app.ProjectID, app.ID, ids[1]); err != nil {
			t.Fatal(err)
		}
		if got := deployStatus(t, deploys, app.ProjectID, app.ID, ids[1]); got.Status != apphost.DeployStatusSucceeded || got.FailureReason != "" {
			t.Errorf("a deploy called %s that serves is %s %q", was, got.Status, got.FailureReason)
		}
	}
	// Twice: an app that already runs is left alone, and so is its history.
	if _, err := apps.Resumed(app.ProjectID, app.ID, ids[0]); err == nil {
		t.Error("an app that is not starting was recorded as started")
	}
}

// A start, and a deletion, end a deploy too, but nobody paused the app: the row keeps saying it was replaced.
func TestPGAppStore_OnlyAPauseIsNamedAsTheEndOfADeploy(t *testing.T) {
	for _, to := range []string{apphost.StatusResuming, apphost.StatusDeleting} {
		apps, app := namedApp(t, "proj_end_"+map[string]string{apphost.StatusResuming: "start", apphost.StatusDeleting: "gone"}[to], apphost.StatusStopped)
		deploys := apphost.NewPostgresDeployStore(sharedDB)
		deploy := sampleDeploy(app.ProjectID, app.ID, "dev")
		if err := deploys.Create(deploy); err != nil {
			t.Fatal(err)
		}
		moveApp(t, apps, app, to)
		if got := deployStatus(t, deploys, app.ProjectID, app.ID, deploy.ID); got.Status != apphost.DeployStatusSuperseded || got.Spec.EndedBy != "" {
			t.Errorf("to %s: the deploy is %s %q", to, got.Status, got.Spec.EndedBy)
		}
	}
}
