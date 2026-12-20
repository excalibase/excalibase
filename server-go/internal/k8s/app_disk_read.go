package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	utilexec "k8s.io/client-go/util/exec"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// A held backup reads an app's disk (EXC-944) from a short pod that mounts the claim read-only in the app's sandbox,
// with the tools image: the disk holds what the tenant wrote, so it is never read in the platform's own pod. The pod only
// sleeps; the platform runs tar in it through exec and streams stdout, since a job's log is not safe for binary data.
// capDACOverride lets root read and open files whatever their owner and mode. Baseline admits it; DAC_READ_SEARCH it refuses.
const capDACOverride corev1.Capability = "DAC_OVERRIDE"

const (
	diskJobReadPrefix = "app-disk-read-"
	// A pod that holds the claim is waited for this long to stop, and then this long to start.
	diskReadStartTimeout = 5 * time.Minute
)

// diskReadCleanupWait bounds waiting for the reader pod to go; the Job's deadline and TTL cover what is late. A var for tests.
var diskReadCleanupWait = 3 * time.Minute

// heldDiskIdleWait is how long the app's own pods are waited for to let go of the claim; a var for tests.
var heldDiskIdleWait = 2 * time.Minute

// AppDiskExists says whether the app's current disk has been made. A disk that cannot be asked about is an error.
func (c *Client) AppDiskExists(ctx context.Context, namespace, appID string, disk apphost.AppDisk) (bool, error) {
	err := c.requireClaim(ctx, namespace, AppDiskClaimName(appID, disk.Generation))
	if errors.Is(err, ErrAppDiskNotCreated) {
		return false, nil
	}
	return err == nil, err
}

// StreamAppDiskExec runs cmd in a pod that mounts the app's disk at /disk read-only and writes its stdout to dst. The
// app must be stopped: the claim admits one pod. ErrAppDiskNotCreated when there is no disk, ErrAppDiskBusy when an app
// pod still holds it after a wait.
func (c *Client) StreamAppDiskExec(ctx context.Context, namespace, appID string, disk apphost.AppDisk, opts DiskJobOptions, cmd []string, dst io.Writer) error {
	claim := AppDiskClaimName(appID, disk.Generation)
	if err := c.requireClaim(ctx, namespace, claim); err != nil {
		return err
	}
	if err := opts.validate(); err != nil {
		return err
	}
	if err := c.waitForNoAppPod(ctx, namespace, appID); err != nil {
		return err
	}
	// Only DAC_OVERRIDE, which the namespaces' baseline pod security level admits (DAC_READ_SEARCH it refuses): root
	// reads files of any owner and mode, and the claim is mounted read-only, so nothing can be written through it.
	if err := c.ensureDiskJobEgressPolicy(ctx, namespace); err != nil {
		return err
	}
	root := int64(0)
	job := diskJob(namespace, diskJobReadPrefix+appID, appID, opts, "sleep "+strconv.FormatInt(int64(opts.Timeout/time.Second), 10),
		[]corev1.Volume{claimVolume("disk", claim, true)},
		[]corev1.VolumeMount{{Name: "disk", MountPath: diskMountPath, ReadOnly: true}},
		&corev1.SecurityContext{RunAsUser: &root, Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"}, Add: []corev1.Capability{capDACOverride},
		}})
	return c.execInDiskJob(ctx, namespace, job, cmd, dst)
}

func (c *Client) execInDiskJob(ctx context.Context, namespace string, job *batchv1.Job, cmd []string, dst io.Writer) error {
	if problems := validation.IsDNS1123Label(job.Name); len(problems) > 0 {
		return fmt.Errorf("%w: cannot name the job %q: %s", ErrAppDiskJob, job.Name, strings.Join(problems, "; "))
	}
	if err := c.deleteDiskJob(ctx, namespace, job.Name, diskReadCleanupWait); err != nil {
		return err
	}
	created, err := c.clientset.BatchV1().Jobs(namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("start %s: %w", job.Name, err)
	}
	defer func() {
		// The disk was read or it was not; a Job that is slow to go is the Job's own deadline and TTL to clear.
		if cleanErr := c.deleteDiskJob(context.WithoutCancel(ctx), namespace, job.Name, diskReadCleanupWait); cleanErr != nil {
			log.Printf("app disk read %s/%s: the reader job is not gone yet: %v", namespace, job.Name, cleanErr)
		}
	}()
	pod, err := c.waitForJobPodRunning(ctx, namespace, created)
	if err != nil {
		return err
	}
	stream := c.streamExec
	if stream == nil {
		stream = c.StreamExecInPod
	}
	if err := stream(ctx, namespace, pod, diskJobContainer, cmd, nil, dst); err != nil {
		var exited utilexec.ExitError
		if errors.As(err, &exited) {
			// The command ran and failed (tar could not read a file): a retry reads the same disk, so it is not a job fault.
			return fmt.Errorf("read the disk: %w", err)
		}
		return fmt.Errorf("%w: read the disk: %w", ErrAppDiskJob, err)
	}
	return nil
}

// waitForNoAppPod waits for the app's pods to be gone: a pod still stopping holds the claim.
func (c *Client) waitForNoAppPod(ctx context.Context, namespace, appID string) error {
	err := wait.PollUntilContextTimeout(ctx, appRolloutPollInterval, heldDiskIdleWait, true, func(ctx context.Context) (bool, error) {
		switch err := c.requireNoAppPod(ctx, namespace, appID); {
		case err == nil:
			return true, nil
		case errors.Is(err, ErrAppDiskBusy):
			return false, nil
		default:
			return false, err
		}
	})
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return ErrAppDiskBusy
	}
	return err
}

// waitForJobPodRunning is the name of the job's pod once its container runs.
func (c *Client) waitForJobPodRunning(ctx context.Context, namespace string, job *batchv1.Job) (string, error) {
	jobName := job.Name
	var name string
	err := wait.PollUntilContextTimeout(ctx, appRolloutPollInterval, diskReadStartTimeout, true, func(ctx context.Context) (bool, error) {
		pods, err := c.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
		if err != nil {
			return false, fmt.Errorf("read the pod of %s: %w", jobName, err)
		}
		for i := range pods.Items {
			pod := &pods.Items[i]
			switch pod.Status.Phase {
			case corev1.PodRunning:
				name = pod.Name
				return true, nil
			case corev1.PodFailed, corev1.PodSucceeded:
				return false, fmt.Errorf("%w: the pod of %s ended before it was read: %s", ErrAppDiskJob, jobName, pod.Status.Reason)
			}
		}
		if len(pods.Items) > 0 {
			return false, nil
		}
		// No pod: the cluster may have refused to make it. That is said at once, not after the start timeout.
		return false, c.podRefusal(ctx, namespace, job)
	})
	if err != nil {
		log.Printf("app disk read %s/%s: %v", namespace, jobName, err)
		var refused *PodRefusedError
		if errors.As(err, &refused) {
			return "", err
		}
		if errors.Is(err, ErrAppDiskJob) {
			return "", err
		}
		return "", fmt.Errorf("%w: its pod did not start in time", ErrAppDiskJob)
	}
	return name, nil
}
