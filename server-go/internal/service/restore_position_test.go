package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1284: a transaction id, an LSN and a restore point name do not say which database they were taken from.

func positions() map[string]domain.RestoreRequest {
	return map[string]domain.RestoreRequest{
		"xid":  {TargetXID: "742"},
		"lsn":  {TargetLSN: "0/5000028"},
		"name": {TargetName: "mark"},
	}
}

func requireRefusedPosition(t *testing.T, what string, err error, says string) {
	t.Helper()
	if !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), says) {
		t.Errorf("%s: got %v, want a refusal saying %q", what, err, says)
	}
}

func TestARebuiltDatabaseRefusesARestoreByPosition(t *testing.T) {
	adapter, _, project := rebuiltProject(t, []int{0, 12}, []int{10})
	ctx := context.Background()
	for kind, req := range positions() {
		for _, backup := range []string{"", "b12"} {
			req.BackupID = backup
			requireRefusedPosition(t, kind+" check", adapter.CheckRestoreTarget(ctx, project, req), "choose a time, or a backup")
			_, err := adapter.InPlaceRecoveryTarget(ctx, project, req)
			requireRefusedPosition(t, kind+" in place", err, "choose a time, or a backup")
		}
	}
}

func TestACopyByPositionOfARebuiltDatabaseCreatesNothing(t *testing.T) {
	f := newInPlaceFixture(t)
	ctx := context.Background()
	f.adapter.SetProjectRegistrar(&fakeRegistrar{})
	f.adapter.SetDatabaseProbe(alwaysAnswers{})
	f.adapter.SetRestorePlanSource(enterprisePlan())
	target, err := f.adapter.InPlaceRecoveryTarget(ctx, f.inst, domain.RestoreRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.adapter.ReplaceDatabase(ctx, f.inst, target); err != nil {
		t.Fatal(err)
	}
	f.dc.createdName = ""
	_, err = f.adapter.Restore(ctx, f.inst, domain.RestoreRequest{TargetXID: "742", TargetProjectID: "copy-1", NewProjectName: "copy"})
	requireRefusedPosition(t, "copy", err, "choose a time, or a backup")
	if f.dc.createdName != "" {
		t.Errorf("created %q", f.dc.createdName)
	}
}

func TestAPositionUsesABackupOnlyWhereItIsDecidable(t *testing.T) {
	ctx := context.Background()
	one, _, project := rebuiltProject(t, []int{0}, nil)
	for kind, req := range positions() {
		if err := one.CheckRestoreTarget(ctx, project, req); err != nil {
			t.Errorf("%s with one backup: %v", kind, err)
		}
	}
	two, _, project := rebuiltProject(t, []int{0, 12}, nil)
	for kind, req := range positions() {
		if kind != "lsn" {
			requireRefusedPosition(t, kind+" with two backups", two.CheckRestoreTarget(ctx, project, req), "backup")
		}
		req.BackupID = "b0"
		if err := two.CheckRestoreTarget(ctx, project, req); err != nil {
			t.Errorf("%s from a named backup: %v", kind, err)
		}
	}
}

func TestAnLSNPicksTheBackupStartedBeforeItsSegment(t *testing.T) {
	ctx := context.Background()
	two, uploader, project := rebuiltProject(t, []int{0, 12}, nil)
	for backup, segment := range map[string]string{"b0": "000000010000000000000003", "b12": "000000010000000000000007"} {
		if _, err := uploader.Upload(ctx, "it", "backups/proj-h/manual/"+backup+".wal", strings.NewReader(segment)); err != nil {
			t.Fatal(err)
		}
	}
	for lsn, want := range map[string]string{"0/5000028": "b0", "0/9000028": "b12", "1/10": "b12"} {
		target, err := two.InPlaceRecoveryTarget(ctx, project, domain.RestoreRequest{TargetLSN: lsn})
		if err != nil {
			t.Errorf("lsn %s: %v", lsn, err)
			continue
		}
		if got := target[inPlaceRequestKey].(domain.RestoreRequest).BackupID; got != want {
			t.Errorf("lsn %s: backup %s, want %s", lsn, got, want)
		}
	}
	_, err := two.InPlaceRecoveryTarget(ctx, project, domain.RestoreRequest{TargetLSN: "0/3000000"})
	requireRefusedPosition(t, "lsn before every backup", err, "backup")
}

func TestAClusterRestoredInPlaceRefusesARestoreByPosition(t *testing.T) {
	rebuilt := restoreHistory{jobs: []domain.RestoreJob{{Status: domain.RestoreStatusCompleted}}}
	untouched := restoreHistory{jobs: []domain.RestoreJob{{Status: domain.RestoreStatusFailed, CurrentStep: domain.RestoreStepSafetyBackup}}}
	for kind, req := range positions() {
		adapter, mock := inPlaceAdapter(t, "completed")
		adapter.SetRestoreHistory(rebuilt)
		_, err := adapter.InPlaceRecoveryTarget(context.Background(), backedUpSource(), req)
		requireRefusedPosition(t, kind+" in place", err, "choose a time, or a backup")
		checker, ok := any(adapter).(RestoreTargetChecker)
		if !ok {
			t.Fatal("the cluster adapter does not refuse a target before the restore is filed")
		}
		requireRefusedPosition(t, kind+" check", checker.CheckRestoreTarget(context.Background(), backedUpSource(), req), "choose a time, or a backup")
		adapter.SetRestoreHistory(untouched)
		withSourceBackup(mock, backupOfMajor("one", 17, "20261007T120000"))
		if err := checker.CheckRestoreTarget(context.Background(), backedUpSource(), req); err != nil {
			t.Errorf("%s with no rebuild: %v", kind, err)
		}
	}
}

// CloudNativePG takes a transaction id or a restore point name only with a backup ID (webhook,
// validateRecoveryTarget), so the choice is made, or refused, before anything is touched.
func TestAClusterNeverGuessesTheBackupOfATransactionOrName(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"xid", "name"} {
		req := positions()[kind]
		adapter, mock := inPlaceAdapter(t, "completed")
		requireRefusedPosition(t, kind+" with no backup", adapter.CheckRestoreTarget(ctx, backedUpSource(), req), "no completed backup")
		withSourceBackup(mock, backupOfMajor("one", 17, "20261007T120000"))
		target, err := adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), req)
		if err != nil || target["backupID"] != "20261007T120000" {
			t.Errorf("%s with one backup: %v %v", kind, target, err)
		}
		withSourceBackup(mock, backupOfMajor("two", 17, "20261008T120000"))
		requireRefusedPosition(t, kind+" check", adapter.CheckRestoreTarget(ctx, backedUpSource(), req), positionNeedsBackup)
		_, err = adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), req)
		requireRefusedPosition(t, kind+" in place", err, positionNeedsBackup)
		req.BackupID = "two"
		if err := adapter.CheckRestoreTarget(ctx, backedUpSource(), req); err != nil {
			t.Errorf("%s from a named backup: %v", kind, err)
		}
	}
	// CloudNativePG picks the backup of an LSN by position itself.
	adapter, mock := inPlaceAdapter(t, "completed")
	withSourceBackup(mock, backupOfMajor("one", 17, "20261007T120000"))
	withSourceBackup(mock, backupOfMajor("two", 17, "20261008T120000"))
	target, err := adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), positions()["lsn"])
	if err != nil || target["backupID"] != nil {
		t.Errorf("lsn: %v %v", target, err)
	}
}

// backupOfMajor is a completed Backup of the source, taken on major.
func backupOfMajor(name string, major int64, barmanID string) *unstructured.Unstructured {
	obj := cnpgBackup(name, "src-postgres", "completed", barmanID)
	_ = unstructured.SetNestedField(obj.Object, major, "status", "majorVersion")
	_ = unstructured.SetNestedField(obj.Object, "0/4000100", "status", "endLSN")
	return obj
}

// A backup from before a major upgrade cannot be replayed by the database that runs now.
func TestAClusterCountsOnlyBackupsOfTheMajorItRuns(t *testing.T) {
	ctx := context.Background()
	adapter, mock := inPlaceAdapter(t, "completed")
	req := positions()["name"]
	withSourceBackup(mock, backupOfMajor("old", 16, "20261001T120000"))
	requireRefusedPosition(t, "only an old major's", adapter.CheckRestoreTarget(ctx, backedUpSource(), req), "no completed backup")
	withSourceBackup(mock, backupOfMajor("new", 17, "20261007T120000"))
	target, err := adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), req)
	if err != nil || target["backupID"] != "20261007T120000" {
		t.Errorf("got %v %v, want the backup of the running major", target, err)
	}
}

// EXC-1291: the position staging was asked for, older than each of several backups, is refused before anything
// is touched. CloudNativePG starts from a backup only if it ended strictly before the position, so one that
// ended at it is no start either; naming that backup stays open.
func TestAClusterRefusesAnLSNNoBackupEndedBefore(t *testing.T) {
	ctx := context.Background()
	adapter, mock := inPlaceAdapter(t, "completed")
	for name, end := range map[string]string{"first": "0/4000100", "second": "0/6000100"} {
		backup := backupOfMajor(name, 17, "20261007T120000")
		_ = unstructured.SetNestedField(backup.Object, end, "status", "endLSN")
		withSourceBackup(mock, backup)
	}
	for _, lsn := range []string{"0/3000000", "0/4000100"} {
		req := domain.RestoreRequest{TargetLSN: lsn}
		requireRefusedPosition(t, "check "+lsn, adapter.CheckRestoreTarget(ctx, backedUpSource(), req), positionBackupTooNew)
		_, err := adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), req)
		requireRefusedPosition(t, "in place "+lsn, err, positionBackupTooNew)
	}
	for _, req := range []domain.RestoreRequest{{TargetLSN: "0/4000101"}, {TargetLSN: "0/4000100", BackupID: "first"}} {
		if _, err := adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), req); err != nil {
			t.Errorf("%s from %q: %v", req.TargetLSN, req.BackupID, err)
		}
	}
}
