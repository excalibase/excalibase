package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1284: a restore from a backup the project does not have is refused before anything is filed, and
// another project's backup gets the answer one that does not exist gets.

func requireUnknownBackup(t *testing.T, checker RestoreTargetChecker, inst *domain.DatabaseInstance, ids ...string) {
	t.Helper()
	for _, id := range ids {
		err := checker.CheckRestoreTarget(context.Background(), inst, domain.RestoreRequest{BackupID: id})
		want := "backup " + id + " is not one of this project's completed backups"
		if !errors.Is(err, ErrRestoreTargetInvalid) || err.Error() != want {
			t.Errorf("%s: got %v, want %q", id, err, want)
		}
	}
}

func TestAClusterRefusesABackupTheProjectDoesNotHave(t *testing.T) {
	adapter, mock := inPlaceAdapter(t, "completed")
	withSourceBackup(mock, backupOfMajor("mine", 17, "20261007T120000"))
	withSourceBackup(mock, cnpgBackup("running-one", "src-postgres", "running", ""))
	withSourceBackup(mock, cnpgBackup("elsewhere", "other-postgres", "completed", "20261007T130000"))
	mock.CRDs["org-other/theirs"] = cnpgBackup("theirs", "other-postgres", "completed", "20261007T140000")

	requireUnknownBackup(t, adapter, backedUpSource(), "no-such-backup", "theirs", "elsewhere", "running-one", "a/b")
	if err := adapter.CheckRestoreTarget(context.Background(), backedUpSource(), domain.RestoreRequest{BackupID: "mine"}); err != nil {
		t.Errorf("its own completed backup: %v", err)
	}
}

func TestASingleHostRefusesABackupTheProjectDoesNotHave(t *testing.T) {
	adapter, _, project := rebuiltProject(t, []int{0}, nil)
	project.BackupEnabled = boolPtr(true)
	for _, record := range []*domain.BackupRecord{
		{ID: "theirs", ProjectID: "proj-other", Status: "COMPLETED", Timestamp: atMinute(1).Format(time.RFC3339), PostgresVersion: "17"},
		{ID: "failed-one", ProjectID: "proj-h", Status: "FAILED", Timestamp: atMinute(2).Format(time.RFC3339), PostgresVersion: "17"},
	} {
		if err := adapter.records.Save(context.Background(), record); err != nil {
			t.Fatal(err)
		}
	}

	requireUnknownBackup(t, adapter, project, "no-such-backup", "theirs", "failed-one")
	for kind, req := range positions() {
		req.BackupID = "no-such-backup"
		if err := adapter.CheckRestoreTarget(context.Background(), project, req); !errors.Is(err, ErrRestoreTargetInvalid) {
			t.Errorf("%s from an unknown backup: %v", kind, err)
		}
	}
	if err := adapter.CheckRestoreTarget(context.Background(), project, domain.RestoreRequest{BackupID: "b0"}); err != nil {
		t.Errorf("its own completed backup: %v", err)
	}
}

func TestMySQLRefusesABackupTheProjectDoesNotHave(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	requireUnknownBackup(t, lab.adapter, lab.source, "no-such-backup", "theirs")
}

func TestSingleHostMySQLRefusesABackupTheProjectDoesNotHave(t *testing.T) {
	f := newHostBackupFixture(t)
	if _, err := f.adapter.TriggerManual(context.Background(), f.inst); err != nil {
		t.Fatal(err)
	}
	requireUnknownBackup(t, f.adapter, f.inst, "no-such-backup", "theirs")
}
