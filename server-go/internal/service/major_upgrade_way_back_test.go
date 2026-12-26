package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1321: after an upgrade some installs drop the older backups, so a text names one only while it is kept.

func failedUpgrade(t *testing.T, backupGone bool) (domain.MajorUpgrade, *domain.DatabaseInstance) {
	t.Helper()
	w, svc := newUpgradeWorld(t, upgradeProject())
	w.backupGone = backupGone
	w.outcome = UpgradeOutcome{Public: "the old version did not start again", Cause: errors.New("revert timed out")}
	w.probeErrs = []error{errors.New("connection refused")}
	if _, err := svc.Start(context.Background(), "proj-up", confirmed("17"), "user-1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	latest, _ := w.runs.LatestMajorUpgrade(context.Background(), "proj-up")
	return *latest, projectRow(t, w)
}

func TestAFailedUpgradeNamesNoBackupThatCannotBeRestored(t *testing.T) {
	run, inst := failedUpgrade(t, true)
	for _, text := range []string{run.Error, inst.FailureReason} {
		if strings.Contains(text, "backup-16") || strings.Contains(text, "new project") {
			t.Errorf("promises what cannot be done: %q", text)
		}
		for _, want := range []string{"did not start again", "contact support", "downloaded", "PostgreSQL 16", "pg_restore"} {
			if !strings.Contains(text, want) {
				t.Errorf("%q does not say %q", text, want)
			}
		}
	}
}

func TestAFailedUpgradeNamesTheBackupItStillHas(t *testing.T) {
	run, inst := failedUpgrade(t, false)
	for _, text := range []string{run.Error, inst.FailureReason} {
		for _, want := range []string{"backup-16", "free project slot", "keep this project and contact support"} {
			if !strings.Contains(text, want) {
				t.Errorf("%q does not say %q", text, want)
			}
		}
	}
}

func waitingUpgrade(t *testing.T, backupGone bool) string {
	t.Helper()
	w, svc := newUpgradeWorld(t, upgradeProject())
	w.backupGone = backupGone
	w.outcome = UpgradeOutcome{Unsettled: true, Public: "still converting"}
	if _, err := svc.Start(context.Background(), "proj-up", confirmed("17"), "u"); err != nil {
		t.Fatal(err)
	}
	latest, _ := w.runs.LatestMajorUpgrade(context.Background(), "proj-up")
	return latest.Error
}

func TestAWaitingUpgradeOffersOnlyAWayOutThatWorks(t *testing.T) {
	gone := waitingUpgrade(t, true)
	if strings.Contains(gone, "backup-16") || strings.Contains(gone, "new project") ||
		!strings.Contains(gone, "PostgreSQL 16 database with pg_restore") {
		t.Errorf("gone: %q", gone)
	}
	if kept := waitingUpgrade(t, false); !strings.Contains(kept, "restore backup backup-16") {
		t.Errorf("kept: %q", kept)
	}
}

func TestARunWithNoUpgraderPromisesNoBackup(t *testing.T) {
	w, svc := newUpgradeWorld(t, upgradeProject())
	run := &domain.MajorUpgrade{ID: "r", ProjectID: "proj-up", FromVersion: "16", ToVersion: "17", SafetyBackupID: "backup-16"}
	if err := w.runs.StartMajorUpgrade(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	svc.cfg.Engines = nil
	svc.recoverClaimed(context.Background(), upgradeProject(), run)
	if strings.Contains(run.Error, "backup-16") || run.Status != domain.MajorUpgradeFailed {
		t.Errorf("run = %+v", run)
	}
}

func keptBackupWorld(t *testing.T) *k8sUpgradeWorld {
	t.Helper()
	w := newK8sUpgradeWorld(t)
	w.mock.CRDs["org-src/safety"] = cnpgBackup("safety", "src-postgres", "completed", "20261007T120000")
	return w
}

func TestK8sKeepsTheBackupOnlyWhileTheClusterWritesTheOldArchive(t *testing.T) {
	ctx := context.Background()
	run := domain.MajorUpgrade{ProjectID: "src", FromVersion: "16", ToVersion: "17", SafetyBackupID: "safety"}
	w := keptBackupWorld(t)
	if !w.upgrader.KeepsBackup(ctx, w.inst, run) {
		t.Fatal("untouched cluster: the backup is there")
	}

	w = keptBackupWorld(t)
	delete(w.mock.CRDs, "org-src/safety")
	if w.upgrader.KeepsBackup(ctx, w.inst, run) {
		t.Error("the backup record is gone")
	}

	for name, store := range map[string][2]string{
		"other store":  {k8s.ArchiveObjectStoreName("src", "pg17"), "cloud"},
		"other server": {k8s.BackupObjectStoreName(domain.NewInfraNames("src")), "pg17"},
	} {
		w = keptBackupWorld(t)
		image := w.image()
		if err := k8s.SetClusterArchive(w.cluster(), image, store[0], store[1]); err != nil {
			t.Fatal(err)
		}
		if w.upgrader.KeepsBackup(ctx, w.inst, run) {
			t.Errorf("%s: the new archive's cycle drops the record", name)
		}
	}

	w = keptBackupWorld(t)
	unstructured.RemoveNestedField(w.cluster().Object, "spec", "plugins")
	if w.upgrader.KeepsBackup(ctx, w.inst, run) {
		t.Error("no archive on the cluster")
	}
	w = keptBackupWorld(t)
	delete(w.mock.CRDs, upgradeCluster)
	if w.upgrader.KeepsBackup(ctx, w.inst, run) {
		t.Error("an unreadable cluster says nothing")
	}
	w = keptBackupWorld(t)
	if w.upgrader.KeepsBackup(ctx, w.inst, domain.MajorUpgrade{ProjectID: "src", FromVersion: "16", ToVersion: "17"}) {
		t.Error("a run without a backup")
	}
}

func TestASingleHostKeepsTheBackup(t *testing.T) {
	u := NewDockerMajorUpgrader(DockerMajorUpgraderConfig{})
	if !u.KeepsBackup(context.Background(), upgradeProject(), domain.MajorUpgrade{SafetyBackupID: "b"}) {
		t.Error("the platform's own records stay")
	}
	if u.KeepsBackup(context.Background(), upgradeProject(), domain.MajorUpgrade{}) {
		t.Error("no backup was taken")
	}
}

func TestTheRefusalOfAPointBeforeTheUpgradeSaysAWayThatWorks(t *testing.T) {
	w := newUpgradedK8sWorld(t)
	req := domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: w.stopped.Add(-time.Hour)}}
	err := w.svc.CheckInPlaceRestorePoint(context.Background(), "src", req)
	if !errors.Is(err, ErrRestorePointBeforeMajorUpgrade) || strings.Contains(err.Error(), "new project") ||
		!strings.Contains(err.Error(), "pg_restore") {
		t.Fatalf("cluster: %v", err)
	}
	host := restorePointBeforeUpgrade(&domain.DatabaseInstance{DeploymentMode: domain.ModeDocker})
	if !errors.Is(host, ErrRestorePointBeforeMajorUpgrade) || !strings.Contains(host.Error(), "restore it into a new project instead") {
		t.Fatalf("single host: %v", host)
	}
}

func singleHostUpgradeProject() *domain.DatabaseInstance {
	project := upgradeProject()
	project.DeploymentMode = domain.ModeDocker
	return project
}

// A single host has no snapshot export, so no text there may send anyone to one.
func TestASingleHostRunThatFailsSpeaksOfNoSnapshot(t *testing.T) {
	w, svc := newUpgradeWorld(t, singleHostUpgradeProject())
	run := &domain.MajorUpgrade{ID: "r", ProjectID: "proj-up", FromVersion: "16", ToVersion: "17", SafetyBackupID: "backup-16"}
	if err := w.runs.StartMajorUpgrade(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	svc.cfg.Engines = nil
	svc.recoverClaimed(context.Background(), singleHostUpgradeProject(), run)
	if strings.Contains(run.Error, "snapshot") || !strings.Contains(run.Error, "contact support") {
		t.Errorf("%q", run.Error)
	}
}

const lostBackups = "backups from before it cannot be restored"

func TestAnAPICallerReadsThatTheOlderBackupsAreLost(t *testing.T) {
	for name, project := range map[string]*domain.DatabaseInstance{"cluster": upgradeProject(), "single host": singleHostUpgradeProject()} {
		cluster := name == "cluster"
		_, svc := newUpgradeWorld(t, project)
		status, err := svc.Status(context.Background(), "proj-up")
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.Start(context.Background(), "proj-up", domain.MajorUpgradeRequest{TargetVersion: "17"}, "u")
		if !errors.Is(err, domain.ErrMajorUpgradeUnconfirmed) {
			t.Fatalf("%s: %v", name, err)
		}
		for where, text := range map[string]string{"status": status.Notice, "refusal": err.Error()} {
			if got := strings.Contains(text, lostBackups); got != cluster {
				t.Errorf("%s %s: %q", name, where, text)
			}
			if got := strings.Contains(text, "snapshot"); got != cluster {
				t.Errorf("%s %s: %q", name, where, text)
			}
		}
	}
}

func TestAnUnconfirmedRequestForAnUnknownProjectIsStillRefused(t *testing.T) {
	_, svc := newUpgradeWorld(t, upgradeProject())
	_, err := svc.Start(context.Background(), "nope", domain.MajorUpgradeRequest{TargetVersion: "17"}, "u")
	if !errors.Is(err, domain.ErrMajorUpgradeUnconfirmed) || strings.Contains(err.Error(), "snapshot") {
		t.Fatal(err)
	}
}
