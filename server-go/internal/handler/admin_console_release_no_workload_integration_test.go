//go:build integration

package handler

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func (f *releaseFixture) sql(statement string, args ...any) {
	f.t.Helper()
	if _, err := f.store.DB().Exec(statement, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *releaseFixture) dueRow() (row string) {
	f.t.Helper()
	if err := f.store.DB().QueryRow(`SELECT COALESCE(string_agg(kind || ' attempts ' || attempts || ' ' || COALESCE(last_error, ''), '; '), 'none') FROM due_work WHERE kind LIKE 'account_%'`).Scan(&row); err != nil {
		f.t.Fatal(err)
	}
	return row
}

// An app that never got a workload, in every status it can have, also when the server died in the middle of its stop:
// the suspension and the release both end, nothing counts as a try, nobody is written to, and its owner can start over.
func TestAnAppWithoutAWorkloadLetsBothEndInEveryStatus(t *testing.T) {
	for _, status := range []string{apphost.StatusCreated, apphost.StatusFailed, apphost.StatusResuming, apphost.StatusPausing, apphost.StatusStopped} {
		t.Run(status, func(t *testing.T) {
			withoutAWorkloadIn(t, status)
		})
	}
}

func withoutAWorkloadIn(t *testing.T, status string) {
	t.Helper()
	f := revFixture(t)
	f.cluster.missing = map[string]bool{secondSuspendedApp: true}
	told := 0
	f.suspensions.SetNotStarted(func(context.Context, string, string, bool) { told++ })
	f.sql(`DELETE FROM app_deploys WHERE app_id = $1`, secondSuspendedApp)
	f.sql(`UPDATE apps SET status = $2, doc = jsonb_set(doc, '{status}', to_jsonb($2::text)) WHERE id = $1`, secondSuspendedApp, status)
	if result := f.suspend(); len(result.AppsFailed) != 0 {
		t.Errorf("staff reads of a failure: %v", result.AppsFailed)
	}
	f.passOn(f.suspensions, 9)
	if row := f.dueRow(); row != "none" {
		t.Errorf("the suspension never ends: %s", row)
	}
	result, err := f.suspensions.Unsuspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID, "appeal")
	if err != nil || len(result.AppsFailed) != 0 || len(result.AppsRestored) != 1 {
		t.Errorf("released: %v, failed %v, restored %v", err, result.AppsFailed, result.AppsRestored)
	}
	f.passOn(f.suspensions, 9)
	if row := f.dueRow(); row != "none" || told != 0 || f.recordedToRestart() != 0 {
		t.Errorf("the release: %s, %d mails, %d rows", row, told, f.recordedToRestart())
	}
	if web, api := f.app(suspendedApp).Status, f.app(secondSuspendedApp).Status; web != apphost.StatusRunning || api == apphost.StatusPausing {
		t.Errorf("the healthy app %s, the one never deployed %s", web, api)
	}
}
