package provisioner

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A backup or restore pod works on an ephemeral volume the size of the
// database disk, which Kubernetes releases only when the pod is deleted, and
// MOCO keeps the last finished Job with its pod until the next one (EXC-1176).

const (
	jobNameLabel = "job-name="
	// jobTrackingFinalizer stays on a pod until its Job has counted it.
	jobTrackingFinalizer = "batch.kubernetes.io/job-tracking"
	failedRunLogLines    = 20
	// failedRunLogWait is how long a failed pod is kept for a log that cannot
	// be read, before its disk matters more.
	failedRunLogWait = time.Hour
)

// ReleaseFinishedJobDisks deletes the finished pods of the project's backup
// and restore Jobs. The Jobs stay: the backup list and status are read from
// them. A failed pod's last log lines are written to the platform log first.
func (p *MySQLProvisioner) ReleaseFinishedJobDisks(ctx context.Context, inst *domain.DatabaseInstance) error {
	namespace, projectID := inst.Namespace, inst.ProjectID
	jobs, err := p.client.ListCRDs(ctx, k8s.JobGVR, namespace)
	if err != nil {
		return fmt.Errorf("list the jobs of %s: %w", projectID, err)
	}
	restore := k8s.MySQLRestoreJobName(inst.Infra)
	var failures []error
	for _, job := range jobs {
		if job.GetName() != restore && !k8s.IsMySQLBackupJob(job, projectID) {
			continue
		}
		failures = append(failures, p.releaseJobDisks(ctx, namespace, projectID, job))
	}
	return errors.Join(failures...)
}

func (p *MySQLProvisioner) releaseJobDisks(ctx context.Context, namespace, projectID string, job *unstructured.Unstructured) error {
	pods, err := p.client.GetPods(ctx, namespace, jobNameLabel+job.GetName())
	if err != nil {
		return fmt.Errorf("list the pods of job %s: %w", job.GetName(), err)
	}
	finished := k8s.MySQLBackupJobState(job).Phase != k8s.MySQLJobRunning
	var failures []error
	for i := range pods {
		pod := &pods[i]
		if !podIsDoneWith(pod, finished) {
			continue
		}
		if pod.Status.Phase == corev1.PodFailed {
			if err := p.recordFailedRun(ctx, namespace, projectID, pod); err != nil {
				failures = append(failures, err)
				continue
			}
		}
		if err := p.client.DeletePod(ctx, namespace, pod.Name); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// podIsDoneWith reports whether nothing will use the pod again: it has ended,
// and its Job is finished or has already counted this failed attempt, whose
// disk the retry may be waiting for.
func podIsDoneWith(pod *corev1.Pod, jobFinished bool) bool {
	switch pod.Status.Phase {
	case corev1.PodSucceeded:
		return jobFinished
	case corev1.PodFailed:
		return jobFinished || !slices.Contains(pod.Finalizers, jobTrackingFinalizer)
	}
	return false
}

// recordFailedRun writes why a run's pod failed to the platform log, which
// outlives the pod.
func (p *MySQLProvisioner) recordFailedRun(ctx context.Context, namespace, projectID string, pod *corev1.Pod) error {
	container, ended, found := failedContainer(pod)
	if !found {
		log.Printf("WARN: mysql job of %s failed: pod %s never ran: %s %s", projectID, pod.Name, pod.Status.Reason, pod.Status.Message)
		return nil
	}
	tail, err := p.client.PodLogTail(ctx, namespace, pod.Name, container, failedRunLogLines)
	if err != nil {
		if time.Since(ended) < failedRunLogWait {
			return fmt.Errorf("read the log of failed pod %s: %w", pod.Name, err)
		}
		log.Printf("WARN: mysql job of %s failed: pod %s removed, its log could not be read: %v", projectID, pod.Name, err)
		return nil
	}
	log.Printf("WARN: mysql job of %s failed: pod %s container %s said: %q", projectID, pod.Name, container, tail)
	return nil
}

// failedContainer is the container that ended the pod, and when.
func failedContainer(pod *corev1.Pod) (string, time.Time, bool) {
	for _, status := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		if end := status.State.Terminated; end != nil && end.ExitCode != 0 {
			return status.Name, end.FinishedAt.Time, true
		}
	}
	return "", time.Time{}, false
}

// NamespaceExists reports whether the project's namespace object is there.
func (p *MySQLProvisioner) NamespaceExists(ctx context.Context, namespace string) (bool, error) {
	return p.client.NamespaceExists(ctx, namespace)
}
