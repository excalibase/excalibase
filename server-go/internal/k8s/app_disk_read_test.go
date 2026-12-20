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
	if security.RunAsUser == nil || *security.RunAsUser != 0 || len(security.Capabilities.Add) != 1 || security.Capabilities.Add[0] != "DAC_OVERRIDE" {
		t.Fatalf("root with only DAC_OVERRIDE (baseline admits it, DAC_READ_SEARCH it refuses): %+v", security)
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

// failedCreate plays the Job controller of a cluster whose pod security or quota refuses the Job's pod: no pod, and a
// FailedCreate event on the Job.
func failedCreate(clientset *fake.Clientset, message string) {
	clientset.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		job := action.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		event := &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: job.Name + ".1", Namespace: job.Namespace},
			InvolvedObject: corev1.ObjectReference{Kind: "Job", Name: job.Name, Namespace: job.Namespace, UID: job.UID},
			Type:           corev1.EventTypeWarning, Reason: "FailedCreate", Message: message,
		}
		return false, nil, clientset.Tracker().Add(event)
	})
}

const podSecurityRefusal = `Error creating: pods "app-disk-read-x-abc12" is forbidden: violates PodSecurity "baseline:latest": non-default capabilities (container "disk" must not include "DAC_READ_SEARCH" in securityContext.capabilities.add)`

// A pod the cluster refuses is reported at once, with a reason that names nothing of the cluster, and the job is removed.
func TestStreamAppDiskExec_ARefusedPodFailsAtOnceWithItsReason(t *testing.T) {
	cases := []struct {
		name, event string
		kind        RefusedPodKind
	}{
		{"pod security", podSecurityRefusal, RefusedBySecurity},
		{"quota", `Error creating: pods "app-disk-read-x-abc12" is forbidden: exceeded quota: tenant-quota, requested: pods=1, used: pods=20, limited: pods=20`, RefusedByQuota},
		{"anything else", `Error creating: admission webhook "x.internal" denied the request`, RefusedOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assertRefusedAtOnce(t, tc.event, tc.kind) })
	}
}

func assertRefusedAtOnce(t *testing.T, event string, kind RefusedPodKind) {
	t.Helper()
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	failedCreate(clientset, event)
	calls := recordExec(c, "x", nil)
	started := time.Now()
	err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh"}, io.Discard)
	var refused *PodRefusedError
	if !errors.As(err, &refused) || refused.Kind != kind || !errors.Is(err, ErrAppDiskJob) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(started) > time.Second || len(*calls) != 0 || jobsLeft(t, clientset) != 0 {
		t.Fatalf("after %s, %d execs, %d jobs left", time.Since(started), len(*calls), jobsLeft(t, clientset))
	}
	for _, internal := range []string{"app-disk-read", testNamespace, "tenant-quota", "x.internal", "DAC_READ_SEARCH"} {
		if strings.Contains(refused.Error(), internal) {
			t.Errorf("%q leaks %q to the customer", refused.Error(), internal)
		}
	}
	if refused.Detail == "" {
		t.Error("the cluster's own words are kept for the log")
	}
}

// The control: the same Job with no refusal and a pod that runs is read, and an event of an older Job of the same name
// (a retry) is not this Job's.
func TestStreamAppDiskExec_AnEventOfAnEarlierJobOfTheSameNameIsNotRead(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	jobPodsRunAs(clientset, corev1.PodRunning)
	old := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "old", Namespace: testNamespace},
		InvolvedObject: corev1.ObjectReference{Kind: "Job", Name: diskJobReadPrefix + app.ID, UID: "an-earlier-job"},
		Reason:         "FailedCreate", Message: podSecurityRefusal,
	}
	if err := clientset.Tracker().Add(old); err != nil {
		t.Fatal(err)
	}
	clientset.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		action.(k8stesting.CreateAction).GetObject().(*batchv1.Job).UID = "this-job"
		return false, nil, nil
	})
	recordExec(c, "x", nil)
	if err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh"}, io.Discard); err != nil {
		t.Fatalf("a refusal of an earlier Job failed this one: %v", err)
	}
}

// The reader pod needs no network: its data leaves through exec. It is fenced from all egress, in the namespace's
// policies, before it starts.
func TestStreamAppDiskExec_FencesTheReaderPodFromAllEgress(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := diskApp()
	deployedApp(t, c, app)
	jobPodsRunAs(clientset, corev1.PodRunning)
	recordExec(c, "x", nil)
	if err := c.StreamAppDiskExec(context.Background(), testNamespace, app.ID, *app.Disk, testDiskJobs, []string{"sh"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	policy, err := clientset.NetworkingV1().NetworkPolicies(testNamespace).Get(context.Background(), diskJobEgressPolicy, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("no egress policy for the disk jobs: %v", err)
	}
	if len(policy.Spec.Egress) != 0 || len(policy.Spec.PolicyTypes) != 1 || policy.Spec.PolicyTypes[0] != "Egress" {
		t.Fatalf("it must deny all egress and say nothing of ingress: %+v", policy.Spec)
	}
	job := diskJob(testNamespace, "n", app.ID, testDiskJobs, "x", nil, nil, &corev1.SecurityContext{})
	selector, err := metav1.LabelSelectorAsSelector(&policy.Spec.PodSelector)
	if err != nil || !selector.Matches(labelSet(job.Spec.Template.Labels)) {
		t.Fatalf("the policy selects the disk jobs' pods: %v", err)
	}
	if selector.Matches(labelSet(map[string]string{"app.kubernetes.io/name": "postgres"})) {
		t.Fatal("the policy selects only disk jobs")
	}
}
