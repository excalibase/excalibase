package service

import (
	"strings"
	"testing"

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
