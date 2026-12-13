package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	utilexec "k8s.io/client-go/util/exec"
)

// jobPodsRunAs plays the Job controller: each created Job gets one pod in the phase given.
func jobPodsRunAs(clientset *fake.Clientset, phase corev1.PodPhase) *[]*batchv1.Job {
	created := &[]*batchv1.Job{}
	clientset.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		job := action.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		*created = append(*created, job.DeepCopy())
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: job.Name + "-x", Namespace: job.Namespace, Labels: map[string]string{"job-name": job.Name}},
			Status:     corev1.PodStatus{Phase: phase},
		}
		if err := clientset.Tracker().Add(pod); err != nil {
			return true, nil, err
		}
		return false, nil, nil
	})
	clientset.PrependReactor("delete", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		_ = clientset.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), action.GetNamespace(), action.(k8stesting.DeleteAction).GetName()+"-x")
		return false, nil, nil
	})
	return created
}

type execCall struct {
	pod, container string
	cmd            []string
}

func recordExec(c *Client, out string, err error) *[]execCall {
	calls := &[]execCall{}
	c.streamExec = func(_ context.Context, _, pod, container string, cmd []string, _ io.Reader, stdout io.Writer) error {
		*calls = append(*calls, execCall{pod, container, cmd})
		_, _ = io.WriteString(stdout, out)
		return err
	}
	return calls
}

func jobsLeft(t *testing.T, clientset *fake.Clientset) int {
	t.Helper()
	list, err := clientset.BatchV1().Jobs(testNamespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return len(list.Items)
}

func TestStreamAppDiskExec_TarsTheDiskInAPodThatMountsItReadOnly(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	jobs := jobPodsRunAs(clientset, corev1.PodRunning)
	calls := recordExec(c, "TARBYTES", nil)
	var dst strings.Builder

	if err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh", "-c", "tar"}, &dst); err != nil {
		t.Fatal(err)
	}
	if dst.String() != "TARBYTES" || len(*calls) != 1 || (*calls)[0].container != "disk" || !strings.HasPrefix((*calls)[0].pod, "app-disk-read-"+app.ID) {
		t.Fatalf("the tar runs in the job's pod: %+v, got %q", *calls, dst.String())
	}
	if len(*jobs) != 1 {
		t.Fatalf("%d jobs, want one reader", len(*jobs))
	}
	pod := (*jobs)[0].Spec.Template.Spec
	volume := pod.Volumes[0].PersistentVolumeClaim
	if volume == nil || volume.ClaimName != AppDiskClaimName(app.ID, 0) || !volume.ReadOnly || !pod.Containers[0].VolumeMounts[0].ReadOnly {
		t.Fatalf("the reader mounts the app's claim read-only: %+v", pod.Volumes)
	}
	security := pod.Containers[0].SecurityContext
	if security.RunAsUser == nil || *security.RunAsUser != 0 || len(security.Capabilities.Add) != 1 || security.Capabilities.Add[0] != "DAC_READ_SEARCH" {
		t.Fatalf("root with only the read capability: %+v", security)
	}
	assertDiskJobPod(t, pod)
	if jobsLeft(t, clientset) != 0 {
		t.Error("the reader job is removed once the disk is read")
	}
}

func TestStreamAppDiskExec_AnExecThatFailsFailsTheReadAndStillRemovesTheJob(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	jobPodsRunAs(clientset, corev1.PodRunning)
	recordExec(c, "", errors.New("exec: connection reset"))
	err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh"}, io.Discard)
	if !errors.Is(err, ErrAppDiskJob) || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("err = %v", err)
	}
	if jobsLeft(t, clientset) != 0 {
		t.Error("the reader job is removed after a failed read")
	}
}

func TestStreamAppDiskExec_APodThatEndedBeforeItWasReadIsAFailure(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	jobPodsRunAs(clientset, corev1.PodFailed)
	calls := recordExec(c, "x", nil)
	err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh"}, io.Discard)
	if !errors.Is(err, ErrAppDiskJob) || len(*calls) != 0 || jobsLeft(t, clientset) != 0 {
		t.Fatalf("err = %v, execs %d, jobs left %d", err, len(*calls), jobsLeft(t, clientset))
	}
}

func TestStreamAppDiskExec_NoClaimYetStartsNothing(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	jobs := jobPodsRunAs(clientset, corev1.PodRunning)
	calls := recordExec(c, "x", nil)
	err := c.StreamAppDiskExec(context.Background(), testNamespace, "app-01h", *diskApp().Disk, testDiskJobs, []string{"sh"}, io.Discard)
	if !errors.Is(err, ErrAppDiskNotCreated) || len(*jobs) != 0 || len(*calls) != 0 {
		t.Fatalf("err = %v with %d jobs", err, len(*jobs))
	}
}

// The control of the test below: the same app with its pod gone is read.
func TestStreamAppDiskExec_AnAppPodThatHoldsTheClaimIsNotReadBeside(t *testing.T) {
	prior := heldDiskIdleWait
	heldDiskIdleWait = 50 * time.Millisecond
	t.Cleanup(func() { heldDiskIdleWait = prior })
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	jobs := jobPodsRunAs(clientset, corev1.PodRunning)
	calls := recordExec(c, "x", nil)
	pod := appPodObject(app, "web-1")
	if _, err := clientset.CoreV1().Pods(testNamespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh"}, io.Discard)
	if !errors.Is(err, ErrAppDiskBusy) || len(*jobs) != 0 || len(*calls) != 0 {
		t.Fatalf("err = %v, jobs %d", err, len(*jobs))
	}
	if err := clientset.CoreV1().Pods(testNamespace).Delete(context.Background(), "web-1", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh"}, io.Discard); err != nil || len(*calls) != 1 {
		t.Fatalf("the same app, its pod gone, is read: %v", err)
	}
}

func TestStreamAppDiskExec_NeedsItsJobOptions(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	if err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, DiskJobOptions{}, []string{"sh"}, io.Discard); !errors.Is(err, ErrAppDiskJob) {
		t.Fatalf("err = %v", err)
	}
}

func TestAppDiskExists(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	if ok, err := c.AppDiskExists(context.Background(), testNamespace, app.ID, *app.Disk); err != nil || ok {
		t.Fatalf("a disk no deploy made: %v %v", ok, err)
	}
	deployedApp(t, c, app)
	if ok, err := c.AppDiskExists(context.Background(), testNamespace, app.ID, *app.Disk); err != nil || !ok {
		t.Fatalf("the disk a deploy made: %v %v", ok, err)
	}
	clientset.PrependReactor("get", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("etcd timeout"))
	})
	if ok, err := c.AppDiskExists(context.Background(), testNamespace, app.ID, *app.Disk); err == nil || ok {
		t.Fatalf("a claim that cannot be read is an error, never 'no disk': %v %v", ok, err)
	}
}

// A reader pod that lingers is waited for a few minutes, never for the disk read's own two hours.
func TestStreamAppDiskExec_ASlowCleanupNeitherWaitsLongNorFailsAReadDisk(t *testing.T) {
	prior := diskReadCleanupWait
	diskReadCleanupWait = 50 * time.Millisecond
	t.Cleanup(func() { diskReadCleanupWait = prior })
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	jobPodsRunAs(clientset, corev1.PodRunning)
	clientset.PrependReactor("delete", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, nil })
	recordExec(c, "x", nil)
	long := testDiskJobs
	long.Timeout = 2 * time.Hour
	started := time.Now()
	err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, long, []string{"sh"}, io.Discard)
	if err != nil || time.Since(started) > 30*time.Second {
		t.Fatalf("a disk that was read is not failed by a slow cleanup, which is given up on after the short wait: %v after %s", err, time.Since(started))
	}
}

// Tar failing is the command's own exit status, a fault of the disk a retry repeats; a stream that broke is the job's.
func TestStreamAppDiskExec_TarsExitStatusIsNotAJobFault(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	jobPodsRunAs(clientset, corev1.PodRunning)
	recordExec(c, "", fmt.Errorf("exec: %w (stderr: tar: permission denied)", utilexec.CodeExitError{Err: errors.New("command terminated with exit code 1"), Code: 1}))
	err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh"}, io.Discard)
	var exited utilexec.ExitError
	if err == nil || errors.Is(err, ErrAppDiskJob) || !errors.As(err, &exited) {
		t.Fatalf("the exit error comes back as it is: %v", err)
	}
	// The control: the same call with a broken stream is a job fault.
	recordExec(c, "", errors.New("exec: connection reset"))
	if err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh"}, io.Discard); !errors.Is(err, ErrAppDiskJob) {
		t.Fatalf("%v", err)
	}
}
