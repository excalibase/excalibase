package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const testGi = int64(1) << 30

// cronJobWithWorkDisk is MOCO's CronJob as it renders the policy's work volume.
func (lab *mysqlAdapterLab) cronJobWithWorkDisk(t *testing.T, size string) {
	t.Helper()
	lab.cronJob()
	name := mysqlSourceNS + "/" + k8s.MySQLBackupCronJobName(domain.NewInfraNames(mysqlSourceProject))
	volume := map[string]interface{}{"name": "work", "ephemeral": map[string]interface{}{"volumeClaimTemplate": map[string]interface{}{
		"spec": map[string]interface{}{"storageClassName": "fast",
			"resources": map[string]interface{}{"requests": map[string]interface{}{"storage": size}}}}}}
	if err := unstructured.SetNestedSlice(lab.mock.CRDs[name].Object, []interface{}{volume},
		"spec", "jobTemplate", "spec", "template", "spec", "volumes"); err != nil {
		t.Fatal(err)
	}
}

func (lab *mysqlAdapterLab) room(bytes int64, tainted bool) {
	lab.mock.VolumeRoom = map[string]int64{"n1": bytes}
	lab.mock.Capacity = k8s.ClusterCapacity{Nodes: []k8s.NodeCapacity{{Name: "n1", Tainted: tainted}}}
}

func (lab *mysqlAdapterLab) manualJobs() []*unstructured.Unstructured {
	var jobs []*unstructured.Unstructured
	for key, obj := range lab.mock.CRDs {
		if obj.GetKind() == "Job" && strings.Contains(key, "-manual-") {
			jobs = append(jobs, obj)
		}
	}
	return jobs
}

// steppedPoller is the default 5 s / 15 min wait on a fake clock; each tick
// runs step with the time waited so far.
func steppedPoller(waited *time.Duration, step func(time.Duration)) provisioner.Poller {
	start := time.Unix(0, 0)
	now := start
	return provisioner.Poller{
		Interval: 5 * time.Second, Timeout: 15 * time.Minute,
		Now: func() time.Time { return now },
		After: func(d time.Duration) <-chan time.Time {
			now = now.Add(d)
			*waited = now.Sub(start)
			if step != nil {
				step(*waited)
			}
			tick := make(chan time.Time, 1)
			tick <- now
			return tick
		},
	}
}

func unscheduledPod(message string) corev1.Pod {
	return corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Message: message}}}}
}

const noRoomMessage = "0/3 nodes are available: 3 node(s) did not have enough free storage."

func assertGivenUp(t *testing.T, lab *mysqlAdapterLab) {
	t.Helper()
	if jobs := lab.manualJobs(); len(jobs) != 0 {
		t.Errorf("the abandoned backup job was left behind: %d", len(jobs))
	}
	records, err := lab.adapter.manualRecords(context.Background(), mysqlSourceProject)
	if err != nil || len(records) != 1 {
		t.Fatalf("records %v %v", records, err)
	}
	for _, record := range records {
		if record.Status != backupStatusFailed {
			t.Errorf("record status %q, want failed", record.Status)
		}
	}
}

func TestTakeSafetyBackup_RefusesBeforeStartingWhenNoServerHasRoom(t *testing.T) {
	cases := map[string]func(*mysqlAdapterLab){
		"too little room":                func(lab *mysqlAdapterLab) { lab.room(testGi, false) },
		"room only on a kept-off server": func(lab *mysqlAdapterLab) { lab.room(100*testGi, true) },
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLAdapterLab(t, sourceKeys()...)
			lab.cronJobWithWorkDisk(t, "5Gi")
			arrange(lab)
			lab.adapter.SetReadyPoller(lab.mocoPoller(k8s.MySQLJobSucceeded))
			_, err := lab.adapter.TakeSafetyBackup(context.Background(), lab.source)
			if !errors.Is(err, ErrNoRoomForRestoreBackup) {
				t.Fatalf("err = %v, want ErrNoRoomForRestoreBackup", err)
			}
			if len(lab.manualJobs()) != 0 || len(lab.records.records) != 0 {
				t.Error("a backup was started though it had nowhere to run")
			}
		})
	}
}

func TestTakeSafetyBackup_WithRoomSucceedsAndKeepsItsJob(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.cronJobWithWorkDisk(t, "5Gi")
	lab.room(5*testGi, false)
	lab.adapter.SetReadyPoller(lab.mocoPoller(k8s.MySQLJobSucceeded))
	if _, err := lab.adapter.TakeSafetyBackup(context.Background(), lab.source); err != nil {
		t.Fatalf("TakeSafetyBackup: %v", err)
	}
	if len(lab.manualJobs()) != 1 {
		t.Error("a finished backup's job was removed")
	}
	if len(lab.mock.VolumeRoomAsked) != 1 || lab.mock.VolumeRoomAsked[0] != "fast" {
		t.Errorf("room asked for %v, want the work volume's class", lab.mock.VolumeRoomAsked)
	}
}

func TestTakeSafetyBackup_RefusesWhenRoomCannotBeRead(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.cronJobWithWorkDisk(t, "5Gi")
	lab.mock.VolumeRoomErr = errors.New("api down")
	lab.adapter.SetReadyPoller(lab.mocoPoller(k8s.MySQLJobSucceeded))
	_, err := lab.adapter.TakeSafetyBackup(context.Background(), lab.source)
	if !errors.Is(err, ErrBackupRoomUnknown) {
		t.Fatalf("err = %v, want ErrBackupRoomUnknown", err)
	}
	if len(lab.manualJobs()) != 0 {
		t.Error("an unreadable report was taken as room")
	}
}

func TestTakeSafetyBackup_StopsAfterTwoMinutesOfAnUnschedulablePod(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.cronJobWithWorkDisk(t, "5Gi")
	lab.room(100*testGi, false)
	lab.mock.Pods = map[string][]corev1.Pod{mysqlSourceNS: {unscheduledPod(noRoomMessage)}}
	var waited time.Duration
	lab.adapter.SetReadyPoller(steppedPoller(&waited, nil))
	_, err := lab.adapter.TakeSafetyBackup(context.Background(), lab.source)
	if !errors.Is(err, ErrNoRoomForRestoreBackup) {
		t.Fatalf("err = %v, want ErrNoRoomForRestoreBackup", err)
	}
	if waited < 2*time.Minute || waited > 2*time.Minute+10*time.Second {
		t.Errorf("waited %s, want about 2 minutes", waited)
	}
	assertGivenUp(t, lab)
}

// A pod Pending for another reason, or short of room only briefly, is waited for.
func TestTakeSafetyBackup_KeepsWaitingForAPodThatMayStillRun(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.cronJobWithWorkDisk(t, "5Gi")
	lab.room(100*testGi, false)
	lab.mock.Pods = map[string][]corev1.Pod{mysqlSourceNS: {unscheduledPod(noRoomMessage)}}
	var waited time.Duration
	lab.adapter.SetReadyPoller(steppedPoller(&waited, func(at time.Duration) {
		switch {
		case at == 90*time.Second:
			lab.mock.Pods[mysqlSourceNS] = []corev1.Pod{unscheduledPod("0/3 nodes are available: insufficient cpu.")}
		case at == 100*time.Second:
			lab.mock.Pods[mysqlSourceNS] = []corev1.Pod{unscheduledPod(noRoomMessage)}
		case at == 3*time.Minute:
			lab.finishManualJobs(k8s.MySQLJobSucceeded)
		}
	}))
	if _, err := lab.adapter.TakeSafetyBackup(context.Background(), lab.source); err != nil {
		t.Fatalf("TakeSafetyBackup: %v (waited %s)", err, waited)
	}
}

func TestTakeSafetyBackup_DeletesItsJobWhenItGivesUp(t *testing.T) {
	for _, outcome := range []string{k8s.MySQLJobFailed, "never finishes"} {
		t.Run(outcome, func(t *testing.T) {
			lab := newMySQLAdapterLab(t, sourceKeys()...)
			lab.cronJobWithWorkDisk(t, "5Gi")
			lab.room(100*testGi, false)
			var waited time.Duration
			lab.adapter.SetReadyPoller(steppedPoller(&waited, func(time.Duration) {
				if outcome == k8s.MySQLJobFailed {
					lab.finishManualJobs(outcome)
				}
			}))
			if _, err := lab.adapter.TakeSafetyBackup(context.Background(), lab.source); err == nil {
				t.Fatal("want an error")
			}
			assertGivenUp(t, lab)
		})
	}
}

func TestTakeSafetyBackup_ItsJobHasAShortDeadline(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.cronJob()
	var waited time.Duration
	var deadline int64
	lab.adapter.SetReadyPoller(steppedPoller(&waited, func(time.Duration) {
		for _, job := range lab.manualJobs() {
			deadline, _, _ = unstructured.NestedInt64(job.Object, "spec", "activeDeadlineSeconds")
		}
		lab.finishManualJobs(k8s.MySQLJobSucceeded)
	}))
	if _, err := lab.adapter.TakeSafetyBackup(context.Background(), lab.source); err != nil {
		t.Fatal(err)
	}
	if deadline != 30*60 {
		t.Errorf("deadline %d s, want 1800", deadline)
	}
}
