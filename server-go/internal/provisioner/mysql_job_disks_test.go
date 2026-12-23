package provisioner

import (
	"bytes"
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	diskNamespace = "org1-p1"
	diskProject   = "p1"
)

func diskJob(name, condition string) *unstructured.Unstructured {
	status := map[string]interface{}{"startTime": "2026-01-02T03:00:00Z"}
	if condition != "" {
		status["conditions"] = []interface{}{map[string]interface{}{"type": condition, "status": "True", "message": "why it ended"}}
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]interface{}{"name": name, "namespace": diskNamespace},
		"status":   status,
	}}
}

func diskPod(job, suffix string, phase corev1.PodPhase) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: job + "-" + suffix, Namespace: diskNamespace, Labels: map[string]string{"job-name": job}},
		Status:     corev1.PodStatus{Phase: phase},
	}
}

func failedDiskPod(job, suffix, container string, ended time.Time) corev1.Pod {
	pod := diskPod(job, suffix, corev1.PodFailed)
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: container, State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, FinishedAt: metav1.NewTime(ended)},
	}}}
	return pod
}

func diskMock(jobs []*unstructured.Unstructured, pods ...corev1.Pod) *k8s.MockClient {
	mock := k8s.NewMockClient()
	mock.ApplyPodSelectors = true
	for _, job := range jobs {
		mock.CRDs[diskNamespace+"/"+job.GetName()] = job
	}
	mock.Pods[diskNamespace] = pods
	return mock
}

func podNames(mock *k8s.MockClient) []string {
	names := []string{}
	for _, pod := range mock.Pods[diskNamespace] {
		names = append(names, pod.Name)
	}
	slices.Sort(names)
	return names
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &out
}

func release(t *testing.T, mock *k8s.MockClient) error {
	t.Helper()
	return releaseNamed(t, mock, domain.NewInfraNames(diskProject))
}

func releaseNamed(t *testing.T, mock *k8s.MockClient, names domain.InfraNames) error {
	t.Helper()
	inst := &domain.DatabaseInstance{ProjectID: diskProject, Namespace: diskNamespace, Infra: names}
	return NewMySQLProvisioner(mock).ReleaseFinishedJobDisks(context.Background(), inst)
}

// The restore Job is found by the database's stored names, not by names derived from its id (EXC-947).
func TestReleaseFinishedJobDisks_FindsTheRestoreJobByTheStoredNames(t *testing.T) {
	stored := domain.NewInfraNames("first-key")
	restore := k8s.MySQLRestoreJobName(stored)
	mock := diskMock([]*unstructured.Unstructured{diskJob(restore, "Complete")}, diskPod(restore, "d", corev1.PodSucceeded))
	if err := releaseNamed(t, mock, stored); err != nil {
		t.Fatal(err)
	}
	if left := podNames(mock); len(left) != 0 {
		t.Errorf("the restore pod still holds its work volume: %v", left)
	}
}

// EXC-1176: a finished run's work volume goes with its pod; the Job stays,
// because the backup list and status are read from it.
func TestReleaseFinishedJobDisks_FreesEveryFinishedRunAndKeepsItsJob(t *testing.T) {
	names := domain.NewInfraNames(diskProject)
	cron := k8s.MySQLBackupCronJobName(names)
	scheduled, manual, failed, restore := cron+"-29000000", cron+"-manual-20260102030405", cron+"-29000001", k8s.MySQLRestoreJobName(names)
	jobs := []*unstructured.Unstructured{
		diskJob(scheduled, "Complete"), diskJob(manual, "Complete"), diskJob(failed, "Failed"), diskJob(restore, "Complete"),
	}
	mock := diskMock(jobs,
		diskPod(scheduled, "a", corev1.PodSucceeded),
		diskPod(manual, "b", corev1.PodSucceeded),
		failedDiskPod(failed, "c", "backup", time.Now()),
		diskPod(restore, "d", corev1.PodSucceeded),
	)
	mock.PodLogs = map[string]string{diskNamespace + "/" + failed + "-c": "the cause"}
	if err := release(t, mock); err != nil {
		t.Fatal(err)
	}
	if left := podNames(mock); len(left) != 0 {
		t.Errorf("pods still holding a work volume: %v", left)
	}
	for _, job := range jobs {
		if _, ok := mock.CRDs[diskNamespace+"/"+job.GetName()]; !ok {
			t.Errorf("job %s was removed; its readers lose the answer", job.GetName())
		}
	}
}

func TestReleaseFinishedJobDisks_LeavesWhatIsStillWorking(t *testing.T) {
	names := domain.NewInfraNames(diskProject)
	cron := k8s.MySQLBackupCronJobName(names)
	running, other, finished := cron+"-29000002", "some-other-job", cron+"-29000003"
	tracked := failedDiskPod(running, "uncounted", "backup", time.Now())
	tracked.Finalizers = []string{"batch.kubernetes.io/job-tracking"}
	mock := diskMock(
		[]*unstructured.Unstructured{diskJob(running, ""), diskJob(other, "Complete"), diskJob(finished, "Complete")},
		diskPod(running, "live", corev1.PodRunning),
		diskPod(running, "waiting", corev1.PodPending),
		// Ended, but the Job has not yet said it is complete.
		diskPod(running, "succeeded", corev1.PodSucceeded),
		tracked,
		diskPod(other, "x", corev1.PodSucceeded),
		diskPod(finished, "stopping", corev1.PodRunning),
	)
	want := podNames(mock)
	if err := release(t, mock); err != nil {
		t.Fatal(err)
	}
	if left := podNames(mock); !slices.Equal(left, want) {
		t.Errorf("left %v, want all of %v", left, want)
	}
}

// A first attempt the Job has counted must not hold the disk its retry needs.
func TestReleaseFinishedJobDisks_FreesACountedAttemptOfARunningJob(t *testing.T) {
	job := k8s.MySQLBackupCronJobName(domain.NewInfraNames(diskProject)) + "-29000004"
	mock := diskMock([]*unstructured.Unstructured{diskJob(job, "")},
		failedDiskPod(job, "first", "backup", time.Now()), diskPod(job, "retry", corev1.PodPending))
	mock.PodLogs = map[string]string{diskNamespace + "/" + job + "-first": "the cause"}
	if err := release(t, mock); err != nil {
		t.Fatal(err)
	}
	if left := podNames(mock); !slices.Equal(left, []string{job + "-retry"}) {
		t.Errorf("left %v, want only the retry", left)
	}
}

// A dump or replay error can hold table names and row data, which staff never
// read: the platform log gets the job, the exit code and a known class only.
func TestReleaseFinishedJobDisks_LogsAFailedRunsClassAndNeverItsLog(t *testing.T) {
	job := k8s.MySQLBackupCronJobName(domain.NewInfraNames(diskProject)) + "-29000005"
	const secret = "salaries"
	for said, class := range map[string]string{
		"ERROR 1062 at line 3: Duplicate entry 'ada@x.test' for key 'salaries.email'": "duplicate key",
		"ERROR 1045: Access denied for user (table salaries)":                         "access denied",
		"write salaries.ibd: no space left on device":                                 "no space left",
		"dial tcp: connect: connection refused while dumping salaries":                "connection failed",
		"NoSuchKey: the backup of salaries":                                           "backup file missing",
		"something new about salaries":                                                "unknown",
	} {
		t.Run(class, func(t *testing.T) {
			pod := failedDiskPod(job, "a", "backup", time.Now())
			mock := diskMock([]*unstructured.Unstructured{diskJob(job, "Failed")}, pod)
			mock.PodLogs = map[string]string{diskNamespace + "/" + pod.Name + "/backup": said}
			logged := captureLog(t)
			if err := release(t, mock); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{job, diskProject, "exit code 1", class} {
				if !strings.Contains(logged.String(), want) {
					t.Errorf("log %q does not say %q", logged.String(), want)
				}
			}
			if strings.Contains(logged.String(), secret) || strings.Contains(logged.String(), "ada@x.test") {
				t.Errorf("the run's own log reached the platform log: %q", logged.String())
			}
		})
	}
}

// The jobs are MOCO's, named after the database's stored names.
func TestReleaseFinishedJobDisks_FindsBackupRunsByTheStoredNames(t *testing.T) {
	stored := domain.NewInfraNames("first-key")
	run := k8s.MySQLBackupCronJobName(stored) + "-29000010"
	mock := diskMock([]*unstructured.Unstructured{diskJob(run, "Complete")}, diskPod(run, "a", corev1.PodSucceeded))
	if err := releaseNamed(t, mock, stored); err != nil {
		t.Fatal(err)
	}
	if left := podNames(mock); len(left) != 0 {
		t.Errorf("the backup pod still holds its work volume: %v", left)
	}
}

func TestReleaseFinishedJobDisks_UnreadableLog(t *testing.T) {
	job := k8s.MySQLBackupCronJobName(domain.NewInfraNames(diskProject)) + "-29000006"
	for name, tc := range map[string]struct {
		ended time.Time
		kept  bool
	}{
		"just failed: kept for the next pass":   {ended: time.Now(), kept: true},
		"failed long ago: the disk comes first": {ended: time.Now().Add(-2 * time.Hour), kept: false},
	} {
		t.Run(name, func(t *testing.T) {
			mock := diskMock([]*unstructured.Unstructured{diskJob(job, "Failed")}, failedDiskPod(job, "a", "backup", tc.ended))
			err := release(t, mock)
			if kept := len(mock.Pods[diskNamespace]) == 1; kept != tc.kept {
				t.Errorf("kept = %v, want %v", kept, tc.kept)
			}
			if tc.kept != (err != nil) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// A pod that failed before any container ran has no log to wait for.
func TestReleaseFinishedJobDisks_FailedBeforeItStarted(t *testing.T) {
	job := k8s.MySQLBackupCronJobName(domain.NewInfraNames(diskProject)) + "-29000007"
	pod := diskPod(job, "a", corev1.PodFailed)
	pod.Status.Reason = "Evicted"
	mock := diskMock([]*unstructured.Unstructured{diskJob(job, "Failed")}, pod)
	logged := captureLog(t)
	if err := release(t, mock); err != nil {
		t.Fatal(err)
	}
	if len(mock.Pods[diskNamespace]) != 0 || !strings.Contains(logged.String(), "Evicted") {
		t.Errorf("pods %v, log %q", podNames(mock), logged.String())
	}
}

func TestReleaseFinishedJobDisks_ReportsWhatItCouldNotDo(t *testing.T) {
	job := k8s.MySQLBackupCronJobName(domain.NewInfraNames(diskProject)) + "-29000008"
	for name, broken := range map[string]func(*k8s.MockClient){
		"list pods":  func(m *k8s.MockClient) { m.GetPodsError = errors.New("down") },
		"delete pod": func(m *k8s.MockClient) { m.DeletePodError = errors.New("forbidden") },
	} {
		t.Run(name, func(t *testing.T) {
			mock := diskMock([]*unstructured.Unstructured{diskJob(job, "Complete")}, diskPod(job, "a", corev1.PodSucceeded))
			broken(mock)
			if err := release(t, mock); err == nil {
				t.Error("want the failure back")
			}
		})
	}
}

func TestMySQLProvisioner_NamespaceExists(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.Namespaces = map[string]bool{diskNamespace: true}
	exists, err := NewMySQLProvisioner(mock).NamespaceExists(context.Background(), diskNamespace)
	if err != nil || !exists {
		t.Errorf("exists = %v, %v", exists, err)
	}
}
