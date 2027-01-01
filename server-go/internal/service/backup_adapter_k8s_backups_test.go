package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const plainFailedWords = "The backup did not finish. Start a new backup; earlier backups are not affected."

// operatorBackup is a Backup in the given phase carrying the operator's own
// error text, which names a pod and a cluster.
func operatorBackup(phase, operatorError string) *unstructured.Unstructured {
	obj := cnpgBackup("src-b1", "src-postgres", phase, "")
	if operatorError != "" {
		_ = unstructured.SetNestedField(obj.Object, operatorError, "status", "error")
	}
	return obj
}

func TestBackupStatusOf_EveryOperatorPhase(t *testing.T) {
	rows := []struct {
		phase, want string
	}{
		{"pending", backupStatusInProgress},
		{"started", backupStatusInProgress},
		{"running", backupStatusInProgress},
		{"finalizing", backupStatusInProgress},
		{"completed", backupStatusCompleted},
		{"failed", backupStatusFailed},
		{"walArchivingFailing", backupStatusFailed},
		{"invalid backup definition", backupStatusFailed},
		{"someNewPhase", backupStatusInProgress},
		{"", backupStatusInProgress},
	}
	// "failed" with the operator's pod-health re-check text, flagged just now,
	// is still running; the same phase with any other text is over.
	flagged := operatorBackup("failed", "while ensuring target pod is healthy: target pod src-postgres-1 is not healthy for backup in cluster src-postgres")
	_ = unstructured.SetNestedField(flagged.Object, flagClock.Format(time.RFC3339), "status", "reconciliationTerminatedAt")
	noStatus := operatorBackup("failed", "while ensuring target pod is healthy: no status found for target pod src-postgres-1 in cluster src-postgres")
	_ = unstructured.SetNestedField(noStatus.Object, flagClock.Format(time.RFC3339), "status", "reconciliationTerminatedAt")
	useClock(t, flagClock.Add(time.Minute))
	for name, obj := range map[string]*unstructured.Unstructured{"podHealthFlag": flagged, "podHealthNoStatus": noStatus} {
		ref := backupRefOf("src", obj)
		if ref.Status != backupStatusInProgress || ref.Error != "" {
			t.Errorf("%s reads %+v, want running with no error", name, ref)
		}
	}
	for _, row := range rows {
		t.Run(row.phase, func(t *testing.T) {
			got := backupRefOf("src", operatorBackup(row.phase, "")).Status
			if got != row.want {
				t.Errorf("phase %q reads %q, want %q", row.phase, got, row.want)
			}
		})
	}
}

// operatorText names a pod, a cluster and a node, as the operator's text does.
const operatorText = "target pod src-postgres-1 is not healthy for backup in cluster src-postgres on node worker-3"

func assertPlainWords(t *testing.T, ref BackupRef) {
	t.Helper()
	if ref.Status != backupStatusFailed {
		t.Fatalf("status %q, want FAILED", ref.Status)
	}
	if ref.Error != plainFailedWords {
		t.Errorf("error %q, want the plain sentence", ref.Error)
	}
	for _, internal := range []string{"src-postgres", "worker-3", "pod", "cluster", "node"} {
		if strings.Contains(ref.Error, internal) {
			t.Errorf("error %q names %q", ref.Error, internal)
		}
	}
}

func TestBackupRefOf_FailedIsToldInPlainWords(t *testing.T) {
	for _, phase := range []string{"failed", "walArchivingFailing", "invalid backup definition"} {
		t.Run(phase, func(t *testing.T) {
			assertPlainWords(t, backupRefOf("src", operatorBackup(phase, operatorText)))
		})
	}
}

func TestBackupRefOf_OnlyAFailedBackupCarriesAnError(t *testing.T) {
	for _, phase := range []string{"pending", "started", "running", "completed", "someNewPhase"} {
		if ref := backupRefOf("src", operatorBackup(phase, operatorText)); ref.Error != "" {
			t.Errorf("phase %q carries error %q", phase, ref.Error)
		}
	}
}

var flagClock = time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

// useClock sets the time backupRefOf reads for the length of the test.
func useClock(t *testing.T, now time.Time) {
	t.Helper()
	old := backupClock
	backupClock = func() time.Time { return now }
	t.Cleanup(func() { backupClock = old })
}

const podHealthText = "while ensuring target pod is healthy: target pod src-postgres-1 is not healthy for backup in cluster src-postgres"

func flaggedBackup(phase, operatorError, flaggedAt string) *unstructured.Unstructured {
	obj := operatorBackup(phase, operatorError)
	if flaggedAt != "" {
		_ = unstructured.SetNestedField(obj.Object, flaggedAt, "status", "reconciliationTerminatedAt")
	}
	return obj
}

func TestBackupStatusOf_PodHealthFlagIsRunningThenFailed(t *testing.T) {
	flag := flagClock.Format(time.RFC3339)
	rows := []struct {
		name, text, flaggedAt string
		age                   time.Duration
		want                  string
	}{
		{"flag 60 seconds old", podHealthText, flag, time.Minute, backupStatusInProgress},
		{"flag just under 10 minutes old", podHealthText, flag, 10*time.Minute - time.Second, backupStatusInProgress},
		{"flag 11 minutes old", podHealthText, flag, 11 * time.Minute, backupStatusFailed},
		{"flag exactly 10 minutes old", podHealthText, flag, 10 * time.Minute, backupStatusFailed},
		{"no time stamp", podHealthText, "", time.Minute, backupStatusFailed},
		{"unreadable time stamp", podHealthText, "yesterday", time.Minute, backupStatusFailed},
		{"plugin failure text", "plugin failed: upload refused", flag, time.Minute, backupStatusFailed},
		{"no text", "", flag, time.Minute, backupStatusFailed},
		{"pod-health words later in the text", "backup stopped while ensuring target pod is healthy", flag, time.Minute, backupStatusFailed},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			useClock(t, flagClock.Add(row.age))
			ref := backupRefOf("src", flaggedBackup("failed", row.text, row.flaggedAt))
			if ref.Status != row.want {
				t.Errorf("reads %q, want %q", ref.Status, row.want)
			}
			if ref.Status == backupStatusFailed && ref.Error != plainFailedWords {
				t.Errorf("a failed backup says %q", ref.Error)
			}
			if ref.Status != backupStatusFailed && ref.Error != "" {
				t.Errorf("a running backup carries error %q", ref.Error)
			}
		})
	}
}

func TestBackupRefOf_FlaggedThenCompletedReadsCompleted(t *testing.T) {
	useClock(t, flagClock.Add(time.Minute))
	obj := flaggedBackup("failed", podHealthText, flagClock.Format(time.RFC3339))
	if ref := backupRefOf("src", obj); ref.Status != backupStatusInProgress {
		t.Fatalf("flagged: %+v", ref)
	}
	// the pod finishes the backup and writes over the whole status
	_ = unstructured.SetNestedMap(obj.Object, map[string]interface{}{
		"phase": "completed", "reconciliationTerminatedAt": flagClock.Add(45 * time.Second).Format(time.RFC3339),
	}, "status")
	if ref := backupRefOf("src", obj); ref.Status != backupStatusCompleted || ref.Error != "" {
		t.Errorf("completed: %+v", ref)
	}
}

func TestBackupRefOf_FlagReadTwiceGivesTheSameAnswer(t *testing.T) {
	useClock(t, flagClock.Add(time.Minute))
	obj := flaggedBackup("failed", podHealthText, flagClock.Format(time.RFC3339))
	first, second := backupRefOf("src", obj), backupRefOf("src", obj)
	if first != second {
		t.Errorf("first %+v, second %+v", first, second)
	}
}

type flagLister struct{ obj *unstructured.Unstructured }

func (l flagLister) List(context.Context, *domain.DatabaseInstance) ([]BackupRef, error) {
	return []BackupRef{backupRefOf("p1", l.obj)}, nil
}

func TestBackupSyncRewritesAFlaggedBackupOnceItSettles(t *testing.T) {
	now := flagClock.Add(time.Minute)
	useClock(t, now)
	obj := flaggedBackup("failed", podHealthText, flagClock.Format(time.RFC3339))
	_ = unstructured.SetNestedField(obj.Object, flagClock.Add(-time.Minute).Format(time.RFC3339), "status", "startedAt")
	records := &syncRecords{}
	sync := NewBackupRecordSync(syncInstances{all: []*domain.DatabaseInstance{k8sPostgres("p1")}}, flagLister{obj}, records, 72*time.Hour)
	sync.now = func() time.Time { return now }

	sync.SyncAll(context.Background())
	if got := records.saved["src-b1"]; got.Status != backupStatusInProgress {
		t.Fatalf("flagged backup is stored %q, want running", got.Status)
	}
	_ = unstructured.SetNestedMap(obj.Object, map[string]interface{}{"phase": "completed", "startedAt": flagClock.Add(-time.Minute).Format(time.RFC3339)}, "status")
	sync.SyncAll(context.Background())
	if got := records.saved["src-b1"]; got.Status != backupStatusCompleted {
		t.Errorf("after it completed the record says %q, want COMPLETED", got.Status)
	}
}

func TestBackupSyncStoresAFlaggedBackupAsFailedOnceTheWindowEnds(t *testing.T) {
	obj := flaggedBackup("failed", podHealthText, flagClock.Format(time.RFC3339))
	_ = unstructured.SetNestedField(obj.Object, flagClock.Add(-time.Minute).Format(time.RFC3339), "status", "startedAt")
	records := &syncRecords{}
	sync := NewBackupRecordSync(syncInstances{all: []*domain.DatabaseInstance{k8sPostgres("p1")}}, flagLister{obj}, records, 72*time.Hour)

	useClock(t, flagClock.Add(time.Minute))
	sync.now = func() time.Time { return flagClock.Add(time.Minute) }
	sync.SyncAll(context.Background())
	if got := records.saved["src-b1"]; got.Status != backupStatusInProgress {
		t.Fatalf("inside the window the record says %q, want running", got.Status)
	}
	useClock(t, flagClock.Add(11*time.Minute))
	sync.now = func() time.Time { return flagClock.Add(11 * time.Minute) }
	sync.SyncAll(context.Background())
	if got := records.saved["src-b1"]; got.Status != backupStatusFailed {
		t.Errorf("after 11 minutes the record says %q, want FAILED", got.Status)
	}
}
