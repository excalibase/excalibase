package k8s

import (
	"context"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RefusedPodKind says in words safe for a customer why the cluster would not make a Job's pod.
type RefusedPodKind string

const (
	RefusedBySecurity RefusedPodKind = "pod security rules"
	RefusedByQuota    RefusedPodKind = "the project's resource quota"
	RefusedOther      RefusedPodKind = "a cluster rule"
)

// PodRefusedError is a Job whose pod the cluster would not make (pod security, quota, an admission rule). A retry
// meets the same refusal until something changes, so it is reported at once. Error() names nothing of the cluster;
// Detail holds the cluster's own words for the log.
type PodRefusedError struct {
	Kind   RefusedPodKind
	Detail string
}

func (e *PodRefusedError) Error() string {
	return fmt.Sprintf("the cluster refused to start the pod that reads the disk (%s)", e.Kind)
}

// Is makes a refusal an app disk job failure too.
func (e *PodRefusedError) Is(target error) bool { return target == ErrAppDiskJob }

func classifyRefusal(message string) RefusedPodKind {
	switch {
	case strings.Contains(message, "violates PodSecurity"):
		return RefusedBySecurity
	case strings.Contains(message, "exceeded quota"):
		return RefusedByQuota
	}
	return RefusedOther
}

// podRefusal is the refusal of the Job's pod, read from the FailedCreate events the Job controller leaves on this Job
// (by its uid: an earlier Job of the same name is not this one). nil when there is none.
func (c *Client) podRefusal(ctx context.Context, namespace string, job *batchv1.Job) error {
	events, err := c.clientset.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{
		FieldSelector: "involvedObject.kind=Job,involvedObject.name=" + job.Name,
	})
	if err != nil {
		// Not being able to read events only loses the early answer: the start timeout still ends the wait.
		return nil
	}
	for i := range events.Items {
		event := &events.Items[i]
		if event.Reason == "FailedCreate" && event.InvolvedObject.Kind == "Job" && event.InvolvedObject.Name == job.Name && event.InvolvedObject.UID == job.UID {
			return &PodRefusedError{Kind: classifyRefusal(event.Message), Detail: event.Message}
		}
	}
	return nil
}
