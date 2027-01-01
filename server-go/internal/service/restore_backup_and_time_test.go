package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func backupAndTime(backup string) domain.RestoreRequest {
	return domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst", BackupID: backup,
		TargetTime: &domain.ZonedTime{Time: time.Date(2026, 9, 26, 22, 40, 0, 0, time.UTC)}}
}

// A MySQL database would go back to the backup and drop the time, on a cluster and on a single host (EXC-1548).
func TestAMySQLRestoreNamesABackupOrATimeNotBoth(t *testing.T) {
	svc := NewBackupService(nil, k8s.NewMockClient(), t.TempDir(), nil)
	for _, mode := range []domain.DeploymentMode{domain.ModeK8s, domain.ModeDocker} {
		for _, restore := range []string{domain.RestoreModeNewProject, domain.RestoreModeInPlace} {
			req := backupAndTime("20260926-223600")
			req.Mode = restore
			inst := &domain.DatabaseInstance{ProjectID: "my", DBType: domain.MySQL, DeploymentMode: mode}
			if err := svc.CheckRestoreTarget(context.Background(), inst, req); !errors.Is(err, ErrRestoreTargetInvalid) {
				t.Errorf("%s, %s: %v, want a refusal", mode, restore, err)
			}
			for _, one := range []domain.RestoreRequest{{BackupID: req.BackupID, Mode: restore}, {TargetTime: req.TargetTime, Mode: restore}} {
				if err := svc.CheckRestoreTarget(context.Background(), inst, one); err != nil {
					t.Errorf("%s, %s: only one of them is refused: %v", mode, restore, err)
				}
			}
		}
	}
}

// Postgres starts from the backup and replays to the time, so both are used.
func TestAHostPostgresRestoreUsesTheBackupAndTheTime(t *testing.T) {
	assertRecoveryTar(t, buildRecoveryTar(backupAndTime("b1")), []string{"recovery_target_time = '2026-09-26 22:40:00.000000+00'", "recovery_target_action = 'promote'"})
}

func TestADocumentDBRestoreUsesTheBackupAndTheTime(t *testing.T) {
	mock := k8s.NewMockClient()
	withSourceBackup(mock, cnpgBackup(sourceBackupName, "src-postgres", "completed", "20260926T223600"))
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	adapter.SetRestoreTargetGuard(&recordingGuard{})
	source := sourceInstance()
	source.DocumentDB = true
	if _, err := adapter.Restore(context.Background(), source, backupAndTime(sourceBackupName)); err != nil {
		t.Fatal(err)
	}
	if target := recoveryTargetOf(t, mock); target["backupID"] != "20260926T223600" || target["targetTime"] != "2026-09-26T22:40:00.000000Z" {
		t.Errorf("got %v", target)
	}
}
