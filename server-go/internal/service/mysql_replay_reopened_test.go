package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// refusedAtTheLastLook is an in-place restore whose backup turns out, with writes stopped and the safety backup taken,
// not to hold every change before the time asked for. atTheLook runs just before that is seen.
func refusedAtTheLastLook(t *testing.T, stopped bool, atTheLook func(*cutRestore)) *cutRestore {
	t.Helper()
	const m = time.Minute
	r := mysqlCutRestore(t)
	if stopped {
		row := r.row(t)
		row.Status, row.CurrentStep, row.FailureReason = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped, "an earlier restore"
		if err := r.world.instances.Update(row); err != nil {
			t.Fatal(err)
		}
	}
	files, err := r.cluster.(*MySQLBackupAdapter).openStore(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	archive := mocoBinlogs(t, logSince(at(6, 0), []loggedChange{{bears: day, made: 60 * m}, {bears: 61 * m, made: 61 * m}}))
	r.world.onStopReplication = func() {
		if writesOpen(r) {
			t.Error("the last look was not taken with writes stopped")
		}
		files.(*fakeShipStore).put(k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))+bigRunKey, archive)
		if atTheLook != nil {
			atTheLook(r)
		}
	}
	return r
}

// A restore refused at the last look leaves the database as it was and taking writes, also when the project was
// stopped before.
func TestMySQLRefusalAtTheLastLookOpensWritesAgain(t *testing.T) {
	for name, stopped := range map[string]bool{"running": false, "stopped before": true} {
		t.Run(name, func(t *testing.T) {
			r := refusedAtTheLastLook(t, stopped, nil)
			before := r.row(t)

			err := r.run()

			requireLostRefusal(t, err, at(6, 0), time.Hour)
			row := r.row(t)
			if !writesOpen(r) || writesStoppedOn(row) || !r.intact() {
				t.Errorf("writes open %v, record %q, database untouched %v", writesOpen(r), row.RollbackLog, r.intact())
			}
			// A project that stays stopped names the backup this try made; one that runs again has nothing to say.
			if row.Status != before.Status || row.CurrentStep != before.CurrentStep || (firstNamedBackup(row.FailureReason) != "") != stopped {
				t.Errorf("row %s %s %q", row.Status, row.CurrentStep, row.FailureReason)
			}
		})
	}
}

// cutRefusalAt fails the n-th outside call of a refused restore, then has the recovery pass look at it.
func cutRefusalAt(t *testing.T, n int, variant walkVariant) {
	t.Helper()
	r := refusedAtTheLastLook(t, false, nil)
	r.at, r.lasting = n, variant.lasting
	_ = r.run()
	hit := r.hit
	r.at = 0
	if variant.killed {
		leftByADeadProcess(t, r)
	} else {
		requireOpenOrSaid(t, r, hit)
	}
	requireOpenAfterTheRecoveryPass(t, r, hit)
	if !r.intact() {
		t.Errorf("cut at %s: the database was removed", hit)
	}
}

// Whatever call fails on the way, the recovery pass finds a database that takes writes or opens it.
func TestMySQLRefusalAtTheLastLookCutAnywhereEndsWithWritesOpen(t *testing.T) {
	for name, variant := range map[string]walkVariant{"once": {}, "unreachable": {lasting: true}, "server killed": {lasting: true, killed: true}} {
		t.Run(name, func(t *testing.T) {
			control := refusedAtTheLastLook(t, false, nil)
			if err := control.run(); !errors.Is(err, ErrRestoreTargetInvalid) {
				t.Fatalf("control: %v", err)
			}
			for n := 1; n <= control.seen; n++ {
				cutRefusalAt(t, n, variant)
			}
		})
	}
}

// leftWithWritesClosed is a refused restore whose server stopped at step, with writes closed.
func leftWithWritesClosed(t *testing.T, step string) *cutRestore {
	t.Helper()
	var left domain.DatabaseInstance
	r := refusedAtTheLastLook(t, false, func(r *cutRestore) {
		left = *r.row(t)
		r.at, r.lasting = r.seen+1, true
	})
	_ = r.run()
	r.at = 0
	if step == domain.RestoreStepStoppingWrites {
		left.CurrentStep, left.FailureReason = step, ""
	}
	if err := r.world.instances.Update(&left); err != nil {
		t.Fatal(err)
	}
	if writesOpen(r) || !writesStoppedOn(r.row(t)) {
		t.Fatalf("writes open %v, record %q", writesOpen(r), left.RollbackLog)
	}
	return r
}

// requireReopened has writes open, nothing on record that closes them, and the database untouched.
func requireReopened(t *testing.T, r *cutRestore) *domain.DatabaseInstance {
	t.Helper()
	row := r.row(t)
	if !writesOpen(r) || writesStoppedOn(row) || !r.intact() {
		t.Fatalf("writes open %v, record %q, database untouched %v", writesOpen(r), row.RollbackLog, r.intact())
	}
	return row
}

// A server that stops between closing writes and the refusal: the recovery pass opens writes by itself. A project
// caught before the replacing step runs again. One caught at it names the backup made just before the restore, which
// is listed as such and can be restored; what was written since is in a backup of its own.
func TestMySQLWritesOpenAfterAServerStoppedBeforeTheRefusal(t *testing.T) {
	for _, step := range []string{domain.RestoreStepStoppingWrites, domain.RestoreStepReplacing} {
		t.Run(step, func(t *testing.T) {
			r := leftWithWritesClosed(t, step)

			recoveryPass(r)

			row := requireReopened(t, r)
			if step == domain.RestoreStepReplacing {
				requireWayBack(t, r, row)
			} else if row.Status != string(domain.StatusActive) || row.FailureReason != "" {
				t.Errorf("row %s %q", row.Status, row.FailureReason)
			}
		})
	}
}

// requireWayBack restores the backup the stopped project names.
func requireWayBack(t *testing.T, r *cutRestore, row *domain.DatabaseInstance) {
	t.Helper()
	named := firstNamedBackup(row.FailureReason)
	if row.CurrentStep != domain.RestoreStepRestoreStopped || !strings.HasPrefix(row.FailureReason, fmt.Sprintf(RestoreHeldFormat, named)) {
		t.Fatalf("row %s %s %q", row.Status, row.CurrentStep, row.FailureReason)
	}
	adapter := r.cluster.(*MySQLBackupAdapter)
	refs, err := adapter.List(context.Background(), row)
	at := slices.IndexFunc(refs, func(ref BackupRef) bool { return ref.ID == named })
	if err != nil || at < 0 || refs[at].Status != backupStatusCompleted {
		t.Fatalf("the backup %q in %+v, %v", named, refs, err)
	}
	if kinds, _ := sinceRestore(row.RollbackLog); kinds[named] != restoreCopyBefore {
		t.Errorf("the backup is listed as %q", kinds[named])
	}
	r.world.onStopReplication = nil
	r.request.TargetTime, r.request.BackupID = nil, named

	if err := r.run(); err != nil {
		t.Fatalf("restoring the backup made just before the restore: %v", err)
	}

	row = r.row(t)
	if point, _, _ := unstructured.NestedString(r.mock.CRDs[r.key].Object, "spec", "restore", "restorePoint"); point != at13 || row.Status != string(domain.StatusActive) {
		t.Errorf("restored to %q, project %s", point, row.Status)
	}
	if copies := restoreCopies(row.RollbackLog); len(copies) != 2 || copies[1].kind != restoreCopyBefore || copies[1].id == named {
		t.Errorf("what was written since is in no backup of its own: %+v", copies)
	}
}

// at13 is when the first backup a test's restore takes is made.
const at13 = "2026-10-11T13:00:00Z"
