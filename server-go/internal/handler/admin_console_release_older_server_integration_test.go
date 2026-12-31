//go:build integration

package handler

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// The name is written by a new server; the app is started and stopped again by an older one, which leaves the old name.
func TestAnOlderServerStartedTheAppInBetween(t *testing.T) {
	f := revFixture(t)
	if _, err := f.deploys.PauseApp(t.Context(), suspendedProject, suspendedApp); err != nil {
		t.Fatal(err)
	}
	older := func(status string) {
		f.sql(`UPDATE apps SET status = $2, doc = jsonb_set(doc, '{status}', to_jsonb($2::text)) WHERE id = $1`, suspendedApp, status)
	}
	older("ACTIVE") // its owner starts it, on the older server
	f.sql(`INSERT INTO abuse_suspension_apps (user_id, project_id, app_id, app_name, previous_replicas, container_id) SELECT $1, project_id, id, 'web', 1, container_id FROM apps WHERE id = $2`, testAliceID, suspendedApp)
	older("PAUSED") // suspended, on the older server
	f.suspend()
	f.release()
	f.passOn(f.suspensions, 9)
	before := f.app(suspendedApp).Status
	f.release()
	if got := f.app(suspendedApp).Status; before != apphost.StatusRunning || got != apphost.StatusRunning {
		t.Errorf("released: %s, after staff's click: %s", before, got)
	}
}

// An app that was created and never deployed has no workload. Suspension and release of its account have to end.
func TestAnAppNeverDeployedLetsBothEnd(t *testing.T) {
	f := revFixture(t)
	f.cluster.missing = map[string]bool{secondSuspendedApp: true}
	f.sql(`DELETE FROM app_deploys WHERE app_id = $1`, secondSuspendedApp)
	f.sql(`UPDATE apps SET status = 'PROVISIONING', doc = jsonb_set(doc, '{status}', '"PROVISIONING"') WHERE id = $1`, secondSuspendedApp)
	ends := func(what string) {
		t.Helper()
		for range 5 {
			f.passOn(f.suspensions, 31)
		}
		if row := f.dueRow(); row != "none" {
			t.Errorf("the %s never ends: %s; web %s, new app %s", what, row, f.app(suspendedApp).Status, f.app(secondSuspendedApp).Status)
		}
	}
	f.suspend()
	ends("suspension")
	f.release()
	ends("release")
}

// A deploy the platform stops because the disk holds more than the plan allows writes PAUSED: that is no owner's pause.
func TestADeployThePlatformStoppedIsNotItsOwnersPause(t *testing.T) {
	f := revFixture(t)
	f.sql(`UPDATE app_deploys SET status = 'rolling' WHERE app_id = $1`, suspendedApp)
	var id string
	f.must(f.store.DB().QueryRow(`SELECT id FROM app_deploys WHERE app_id = $1 ORDER BY created_at DESC LIMIT 1`, suspendedApp).Scan(&id))
	f.must(apphost.NewPostgresDeployStore(f.store.DB()).Finish(id, apphost.DeployStatusFailed, "the disk is above the plan", time.Now(), apphost.StatusStopped))
	if app := f.app(suspendedApp); app.Status != apphost.StatusStopped || app.StoppedBy == apphost.StopByOwner {
		t.Errorf("a failed deploy the platform stopped: %s by %q", app.Status, app.StoppedBy)
	}
}
