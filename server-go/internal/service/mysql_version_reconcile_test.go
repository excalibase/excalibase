package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// An upgrade followed by a restart of this server, a pause or a slow rollout is settled by the sweep from what
// the servers run: a restore picks its image from the recorded version.
func TestTheRoleSweepRecordsTheVersionTheMySQLServersRun(t *testing.T) {
	newest := config.DefaultMySQLVersion()
	for name, tc := range map[string]struct{ running, want string }{
		"the servers moved on":    {newest, newest},
		"the servers did not yet": {"8.4.9", "8.4.9"},
	} {
		svc, store, mock := setupMySQLTest(t)
		inst := provisionMySQL(t, svc, store, "8.4.9")
		runMySQLVersion(t, mock, inst.Namespace, tc.running)

		svc.RunRoleReconcile(context.Background(), reconcileLeader{leads: true})

		row, err := store.FindByProjectID(inst.ProjectID)
		if err != nil || row.MySQLVersion != tc.want {
			t.Errorf("%s: recorded %q (%v), want %q", name, row.MySQLVersion, err, tc.want)
		}
	}
}

// EXC-1241: a rollout that finishes after the upgrade stopped waiting takes its sentence off the project by itself.
func TestTheRoleSweepDropsTheUnfinishedUpgradeSentenceOnceTheServersMovedOn(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "8.4.9")
	newest := config.DefaultMySQLVersion()
	runMySQLVersion(t, mock, inst.Namespace, "8.4.9")
	if err := svc.UpgradeVersion(context.Background(), inst.ProjectID, newest); err != nil {
		t.Fatal(err)
	}
	if row, _ := store.FindByProjectID(inst.ProjectID); row.FailureReason == "" {
		t.Fatal("setup: nothing was said")
	}
	runMySQLVersion(t, mock, inst.Namespace, newest)

	svc.RunRoleReconcile(context.Background(), reconcileLeader{leads: true})

	row, err := store.FindByProjectID(inst.ProjectID)
	if err != nil || row.FailureReason != "" || row.MySQLVersion != newest {
		t.Errorf("version %q says %q (%v)", row.MySQLVersion, row.FailureReason, err)
	}
}
