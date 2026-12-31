//go:build integration

package apphost_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

var anyStop = []string{apphost.StatusRunning, apphost.StatusFailed, apphost.StatusPausing}

// namedApp is a new app of a project of its own, in the given status.
func namedApp(t *testing.T, project, status string) (*apphost.PostgresAppStore, *apphost.App) {
	t.Helper()
	ensureProjects(t, project)
	store := newPGAppStore(t)
	app := sampleApp(project, project+"_app", "web")
	if err := store.Create(app, 5); err != nil {
		t.Fatal(err)
	}
	moveApp(t, store, app, status)
	return store, app
}

func moveApp(t *testing.T, store *apphost.PostgresAppStore, app *apphost.App, status string) {
	t.Helper()
	if _, err := store.Transition(app.ProjectID, app.ID, apphost.AllStatuses(), status); err != nil {
		t.Fatal(err)
	}
}

func wantStopped(t *testing.T, store *apphost.PostgresAppStore, app *apphost.App, status string, by apphost.StoppedBy) {
	t.Helper()
	got, err := store.Get(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != status || got.StoppedBy != by {
		t.Errorf("app is %s stopped by %q, want %s by %q", got.Status, got.StoppedBy, status, by)
	}
}

func TestPGAppStore_AStopWritesWhoAsksAndTheNameLivesWhileItIsStopped(t *testing.T) {
	store, app := namedApp(t, "proj_stop_name", apphost.StatusRunning)
	stopped, err := store.Stop(app.ProjectID, app.ID, anyStop, apphost.StopByCredit)
	if err != nil || stopped.Status != apphost.StatusPausing || stopped.StoppedBy != apphost.StopByCredit {
		t.Fatalf("Stop = %+v, %v", stopped, err)
	}
	moveApp(t, store, app, apphost.StatusStopped)
	wantStopped(t, store, app, apphost.StatusStopped, apphost.StopByCredit)

	held, _ := store.Get(app.ProjectID, app.ID)
	held.StoppedBy = apphost.StopByOwner // an edit cannot name anybody
	if err := store.Update(held, held.Version); err != nil {
		t.Fatal(err)
	}
	wantStopped(t, store, app, apphost.StatusStopped, apphost.StopByCredit)

	moveApp(t, store, app, apphost.StatusResuming)
	wantStopped(t, store, app, apphost.StatusResuming, "")
}

func TestPGAppStore_TheOwnersStopAlwaysCountsAndNoOtherTakesAName(t *testing.T) {
	store, app := namedApp(t, "proj_stop_owner", apphost.StatusRunning)
	fromStopped := append([]string{apphost.StatusStopped}, anyStop...)
	for _, step := range []struct {
		by         apphost.StoppedBy
		from       []string
		then, want apphost.StoppedBy
		status     string
	}{
		{apphost.StopBySuspension, anyStop, "", apphost.StopBySuspension, apphost.StatusPausing},
		{apphost.StopByCrashGuard, anyStop, "", apphost.StopBySuspension, apphost.StatusPausing},
		{apphost.StopByOwner, anyStop, "", apphost.StopByOwner, apphost.StatusPausing},
		{apphost.StopBySuspension, fromStopped, "", apphost.StopByOwner, apphost.StatusPausing},
	} {
		if _, err := store.Stop(app.ProjectID, app.ID, step.from, step.by); err != nil {
			t.Fatalf("stop by %s: %v", step.by, err)
		}
		wantStopped(t, store, app, step.status, step.want)
	}

	moveApp(t, store, app, apphost.StatusRunning)
	if _, err := store.Stop(app.ProjectID, app.ID, anyStop, apphost.StopByCodeCheck); err != nil {
		t.Fatal(err)
	}
	moveApp(t, store, app, apphost.StatusStopped)
	if _, err := store.Stop(app.ProjectID, app.ID, anyStop, apphost.StopByOwner); err != nil {
		t.Fatalf("the owner's pause of a paused app: %v", err)
	}
	wantStopped(t, store, app, apphost.StatusStopped, apphost.StopByOwner)
}

func TestPGAppStore_AStopThatIsRefusedWritesNothing(t *testing.T) {
	store, app := namedApp(t, "proj_stop_refused", apphost.StatusStopped)
	if _, err := store.Stop(app.ProjectID, app.ID, anyStop, apphost.StopBySuspension); !errors.Is(err, apphost.ErrAppStatusConflict) {
		t.Errorf("a suspension's stop of a paused app: %v", err)
	}
	wantStopped(t, store, app, apphost.StatusStopped, "")
	moveApp(t, store, app, apphost.StatusCreated)
	if _, err := store.Stop(app.ProjectID, app.ID, anyStop, apphost.StopByOwner); !errors.Is(err, apphost.ErrAppStatusConflict) {
		t.Errorf("a stop of an app never deployed: %v", err)
	}
	wantStopped(t, store, app, apphost.StatusCreated, "")
	for name, ids := range map[string][2]string{"no project": {"", app.ID}, "no app": {app.ProjectID, ""}} {
		if _, err := store.Stop(ids[0], ids[1], anyStop, apphost.StopByOwner); err == nil {
			t.Errorf("%s: a stop was taken", name)
		}
	}
}

// A deploy of a paused app may be rolling out when its owner clicks pause. The click only says the app stays theirs:
// cutting the deploy off here would leave its pods running on an app that reads paused.
func TestPGAppStore_TheOwnersPauseOfAPausedAppLeavesItsDeployAlone(t *testing.T) {
	store, app := namedApp(t, "proj_stop_deploy", apphost.StatusStopped)
	deploys := apphost.NewPostgresDeployStore(sharedDB)
	deploy := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deploys.Create(deploy); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stop(app.ProjectID, app.ID, anyStop, apphost.StopByOwner); err != nil {
		t.Fatal(err)
	}
	wantStopped(t, store, app, apphost.StatusStopped, apphost.StopByOwner)
	latest, err := deploys.GetLatest(app.ProjectID, app.ID)
	if err != nil || latest.Status != apphost.DeployStatusPending {
		t.Fatalf("the deploy is %+v, %v: want it still pending", latest, err)
	}
	if err := deploys.Finish(deploy.ID, apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err != nil {
		t.Fatal(err)
	}
	wantStopped(t, store, app, apphost.StatusRunning, "")
}

func TestPGDeployStore_ADeployOfNoCopiesIsTheOwnersPause(t *testing.T) {
	store, app := namedApp(t, "proj_stop_zero", apphost.StatusRunning)
	deploys := apphost.NewPostgresDeployStore(sharedDB)
	for i, step := range []struct {
		deploy, app string
		want        apphost.StoppedBy
	}{
		{apphost.DeployStatusSucceeded, apphost.StatusStopped, apphost.StopByOwner},
		{apphost.DeployStatusSucceeded, apphost.StatusRunning, ""},
		{apphost.DeployStatusFailed, apphost.StatusStopped, ""},
	} {
		deploy := sampleDeploy(app.ProjectID, app.ID, "dev-"+string(rune('a'+i)))
		if err := deploys.Create(deploy); err != nil {
			t.Fatal(err)
		}
		if err := deploys.Finish(deploy.ID, step.deploy, "", time.Now(), step.app); err != nil {
			t.Fatal(err)
		}
		wantStopped(t, store, app, step.app, step.want)
	}
}

// Another customer's app of the same id is never reached through this one's project.
func TestPGAppStore_AStopAndAKeepReachOnlyTheirOwnProject(t *testing.T) {
	ensureProjects(t, "proj_stop_mine", "proj_stop_theirs")
	store := newPGAppStore(t)
	mine, theirs := sampleApp("proj_stop_mine", "app_shared_id", "web"), sampleApp("proj_stop_theirs", "app_shared_id", "web")
	for _, app := range []*apphost.App{mine, theirs} {
		if err := store.Create(app, 5); err != nil {
			t.Fatal(err)
		}
		moveApp(t, store, app, apphost.StatusRunning)
	}
	if _, err := store.Stop("proj_stop_nobody", mine.ID, anyStop, apphost.StopByOwner); !errors.Is(err, apphost.ErrAppNotFound) {
		t.Errorf("a stop in a project that does not have the app: %v", err)
	}
	if _, err := store.Stop(mine.ProjectID, mine.ID, anyStop, apphost.StopBySuspension); err != nil {
		t.Fatal(err)
	}
	moveApp(t, store, mine, apphost.StatusStopped)
	if err := store.KeepStopped(mine.ProjectID, mine.ID); err != nil {
		t.Fatal(err)
	}
	wantStopped(t, store, mine, apphost.StatusStopped, apphost.StopByOwner)
	wantStopped(t, store, theirs, apphost.StatusRunning, "")
	if err := store.KeepStopped(theirs.ProjectID, theirs.ID); err != nil {
		t.Fatal(err)
	}
	wantStopped(t, store, theirs, apphost.StatusRunning, "")
}

func TestPGAppStore_AFullDiskWritesNeitherTheStopNorTheName(t *testing.T) {
	store, app := namedApp(t, "proj_stop_full", apphost.StatusRunning)
	deploys := apphost.NewPostgresDeployStore(sharedDB)
	if err := deploys.Create(sampleDeploy(app.ProjectID, app.ID, "dev-1")); err != nil {
		t.Fatal(err)
	}
	// The disk fills between the app's write and the deploys' write.
	for _, statement := range []string{
		`CREATE FUNCTION stop_disk_full() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no space' USING ERRCODE = 'disk_full'; END $$`,
		`CREATE TRIGGER stop_disk_full BEFORE UPDATE ON app_deploys FOR EACH ROW WHEN (NEW.project_id = 'proj_stop_full') EXECUTE FUNCTION stop_disk_full()`,
	} {
		if _, err := sharedDB.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := sharedDB.Exec(`DROP TRIGGER stop_disk_full ON app_deploys; DROP FUNCTION stop_disk_full()`); err != nil {
			t.Error(err)
		}
	})
	if _, err := store.Stop(app.ProjectID, app.ID, anyStop, apphost.StopByOwner); err == nil {
		t.Fatal("a stop that could not be written was taken")
	}
	wantStopped(t, store, app, apphost.StatusRunning, "")
}

// The owner and a suspension stop the same app at the same moment: whoever is first, the app stays the owner's.
func TestPGAppStore_AnOwnersStopBesideAnotherAlwaysWins(t *testing.T) {
	store, app := namedApp(t, "proj_stop_twice", apphost.StatusRunning)
	for range 25 {
		moveApp(t, store, app, apphost.StatusRunning)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, by := range []apphost.StoppedBy{apphost.StopByOwner, apphost.StopBySuspension} {
			wg.Go(func() {
				<-start
				if _, err := store.Stop(app.ProjectID, app.ID, anyStop, by); err != nil {
					t.Error(err)
				}
			})
		}
		close(start)
		wg.Wait()
		wantStopped(t, store, app, apphost.StatusPausing, apphost.StopByOwner)
		if t.Failed() {
			return
		}
	}
}
