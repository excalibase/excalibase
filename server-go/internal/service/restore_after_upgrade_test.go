package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1284: right after a major upgrade the database has no backup of its own major yet.

func TestASingleHostWithOnlyAnOldMajorsBackupsRefusesUpFront(t *testing.T) {
	adapter, _, project := rebuiltProject(t, []int{0, 12}, nil)
	project.PostgresVersion = "18"
	ctx := context.Background()
	for kind, req := range positions() {
		err := adapter.CheckRestoreTarget(ctx, project, req)
		requireRefusedPosition(t, kind, err, "no completed backup")
		// One taken now is past the position and could not be replayed back to it.
		if err != nil && strings.Contains(err.Error(), "take a backup") {
			t.Errorf("%s: the refusal offers a backup that cannot reach the position: %v", kind, err)
		}
	}
	// A moment was refused this way already.
	requireRefusedPosition(t, "time", adapter.CheckRestoreTarget(ctx, project, timeRequest(30)), "no backup was taken before")
}

func TestAClusterJustUpgradedRefusesAMomentBeforeItsFirstNewBackup(t *testing.T) {
	ctx := context.Background()
	instances, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := instances.Create(backedUpSource()); err != nil {
		t.Fatal(err)
	}
	runs := newMemMajorUpgrades(instances)
	converted := decDay(10, 0)
	runs.runs["up"] = &domain.MajorUpgrade{ID: "up", ProjectID: "src", FromVersion: "16", ToVersion: "17", Converted: true,
		Status: domain.MajorUpgradeCompleted, WritesStoppedAt: &converted, ConvertedAt: &converted}
	archive := &fakeArchive{objects: map[string]fakeArchiveObject{}}
	archive.backup(srcArchive, "20261217T080000", 1, "0/5000120", decDay(8, 0))
	upgraded := archivePrefix(r2Storage().Bucket, "src", "pg17")

	target := func(hour int) (map[string]interface{}, error) {
		adapter, _ := inPlaceAdapter(t, "completed")
		adapter.SetRestoreTargetGuard(refusingGuard{})
		adapter.SetArchiveReader(reading(archive))
		adapter.SetMajorUpgradeArchives(NewMajorUpgradeArchives(runs))
		return adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), domain.RestoreRequest{TargetTime: zonedAt(decDay(hour, 0))})
	}
	if _, err := target(11); !errors.Is(err, ErrRestoreTargetNoBackup) {
		t.Errorf("before the first backup of the new major: %v", err)
	}
	archive.backup(upgraded, "20261217T115000", 1, "0/9000120", decDay(12, 0))
	if _, err := target(11); !errors.Is(err, ErrRestoreTargetNoBackup) {
		t.Errorf("still before it: %v", err)
	}
	got, err := target(13)
	if err != nil || got["backupID"] != nil {
		t.Errorf("after it: %v %v, want the target as asked", got, err)
	}
}

// An LSN says where a backup stands to it, so one that only newer backups could serve is refused before anything
// is touched. A transaction id or a restore point name says no such thing.
func TestASingleHostRefusesAnLSNOnlyNewerBackupsCouldServe(t *testing.T) {
	ctx := context.Background()
	for name, backups := range map[string][]int{"the only one": {0}, "all of several": {0, 12}} {
		adapter, uploader, project := rebuiltProject(t, backups, nil)
		for _, m := range backups {
			note := strings.NewReader("000000010000000000000007")
			if _, err := uploader.Upload(ctx, "it", fmt.Sprintf("backups/proj-h/manual/b%d.wal", m), note); err != nil {
				t.Fatal(err)
			}
		}
		for _, named := range []string{"", "b0"} {
			req := domain.RestoreRequest{TargetLSN: "0/5000028", BackupID: named}
			requireRefusedPosition(t, name+" check "+named, adapter.CheckRestoreTarget(ctx, project, req), "choose a time, or an earlier backup")
			_, err := adapter.InPlaceRecoveryTarget(ctx, project, req)
			requireRefusedPosition(t, name+" in place "+named, err, "choose a time, or an earlier backup")
		}
		// Its own segment, or a later one, is for the recovery to reach.
		for _, lsn := range []string{"0/7000028", "0/9000028"} {
			req := domain.RestoreRequest{TargetLSN: lsn, BackupID: "b0"}
			if err := adapter.CheckRestoreTarget(ctx, project, req); err != nil {
				t.Errorf("%s %s: %v", name, lsn, err)
			}
		}
	}
}

func TestAClusterRefusesAnLSNOnlyNewerBackupsCouldServe(t *testing.T) {
	ctx := context.Background()
	adapter, mock := inPlaceAdapter(t, "completed")
	newer := backupOfMajor("new", 17, "20261007T120000")
	_ = unstructured.SetNestedField(newer.Object, "0/7000100", "status", "endLSN")
	withSourceBackup(mock, newer)
	for _, named := range []string{"", "new"} {
		req := domain.RestoreRequest{TargetLSN: "0/5000028", BackupID: named}
		requireRefusedPosition(t, "check "+named, adapter.CheckRestoreTarget(ctx, backedUpSource(), req), "choose a time, or an earlier backup")
		_, err := adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), req)
		requireRefusedPosition(t, "in place "+named, err, "choose a time, or an earlier backup")
	}
	later := domain.RestoreRequest{TargetLSN: "0/9000028"}
	if err := adapter.CheckRestoreTarget(ctx, backedUpSource(), later); err != nil {
		t.Errorf("an LSN after the backup: %v", err)
	}
	// A backup that does not say where it ended cannot be compared: without a backup named that is refused, with
	// the way out, and a named one is left to the operator.
	silent := backupOfMajor("silent", 17, "20261006T120000")
	unstructured.RemoveNestedField(silent.Object, "status", "endLSN")
	withSourceBackup(mock, silent)
	unsure := domain.RestoreRequest{TargetLSN: "0/5000028"}
	requireRefusedPosition(t, "one of them says nothing", adapter.CheckRestoreTarget(ctx, backedUpSource(), unsure), positionBackupUnplaced)
	_, err := adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), unsure)
	requireRefusedPosition(t, "in place, one of them says nothing", err, positionBackupUnplaced)
	unsure.BackupID = "silent"
	if err := adapter.CheckRestoreTarget(ctx, backedUpSource(), unsure); err != nil {
		t.Errorf("the silent one named: %v", err)
	}
	// One that is known to have ended before it serves it, whatever the others say.
	if err := adapter.CheckRestoreTarget(ctx, backedUpSource(), domain.RestoreRequest{TargetLSN: "0/9000028"}); err != nil {
		t.Errorf("after a known one: %v", err)
	}
}

// The cloud restore in place learns the same from the failed recovery pod, and says so in the same error.
func TestAClusterRestoredInPlaceReportsAPointItsRecoveryNeverFound(t *testing.T) {
	ctx := context.Background()
	adapter, mock := inPlaceAdapter(t, "completed")
	withSourceBackup(mock, backupOfMajor("one", 17, "20261007T120000"))
	target, err := adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), positions()["xid"])
	if err != nil {
		t.Fatal(err)
	}
	failedRecovery := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "src-postgres-1-full-recovery-abcde",
		Labels: map[string]string{"cnpg.io/jobRole": "full-recovery", "cnpg.io/cluster": "src-postgres"}},
		Status: corev1.PodStatus{Phase: corev1.PodFailed}}
	// Removal of the old cluster completes; the new one stays in CNPG's phase for a recovery, and its pod fails.
	now := time.Unix(0, 0)
	stuck := operatorPoller(mock, "completed")
	stuck.Now = func() time.Time { return now }
	stuck.After = func(d time.Duration) <-chan time.Time {
		now = now.Add(d)
		if cluster, ok := mock.CRDs[srcCluster]; ok {
			_ = unstructured.SetNestedMap(cluster.Object, map[string]interface{}{"phase": "Setting up primary"}, "status")
			mock.Pods["org-src"] = []corev1.Pod{failedRecovery}
			mock.PodLogs["org-src/"+failedRecovery.Name] = "FATAL: " + recoveryNotReachedMessage
		}
		ch := make(chan time.Time, 1)
		ch <- now
		return ch
	}
	adapter.SetReadyPoller(stuck)
	replaced := adapter.ReplaceDatabase(ctx, backedUpSource(), target)
	if !errors.Is(replaced, ErrRestoreTargetNotReached) || now.Sub(time.Unix(0, 0)) > 10*time.Second {
		t.Fatalf("replace = %v after %s", replaced, now.Sub(time.Unix(0, 0)))
	}
	// And that error, as the adapter wrapped it, is what the customer's answer is made from.
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{replaced}
	var public *InPlaceRestoreError
	if err := restorer.Restore(ctx, w, "proj-a", restoreAt()); !errors.As(err, &public) {
		t.Fatalf("got %v", err)
	}
	t.Logf("the customer reads: %s", public.Public)
	if !strings.Contains(public.Public, "The point you asked for was not found in the backup that was used") {
		t.Errorf("says %q", public.Public)
	}
}
