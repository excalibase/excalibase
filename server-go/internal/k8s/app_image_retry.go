package k8s

import (
	"context"
	"log"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
)

const (
	// The kubelet fetches a pod's image again by itself after some seconds, so one failed fetch ends nothing
	// (EXC-1549). A refusal ends it at the second: the first may have gone out before the node had read a new
	// login. A registry that did not answer gets one try more.
	refusedFetches   = 2
	silentFetches    = 3
	noEventsPatience = time.Minute

	eventFailed        = "Failed"
	failedToPullPrefix = "Failed to pull image "
)

// fetchReasons are the waiting reasons of a container whose image the kubelet will ask for again.
var fetchReasons = map[string]bool{"ImagePullBackOff": true, "ErrImagePull": true}

type imageRetryKey struct{}

// OnImageRetry has every look at pods under ctx tell why an image is being fetched again after a failed fetch, or ""
// once it no longer is. Whoever asked further out is told as well.
func OnImageRetry(ctx context.Context, tell func(why string)) context.Context {
	return context.WithValue(ctx, imageRetryKey{}, func(why string) {
		TellImageRetry(ctx, why)
		tell(why)
	})
}

// TellImageRetry tells whoever asked with OnImageRetry, if anybody did.
func TellImageRetry(ctx context.Context, why string) {
	if tell, ok := ctx.Value(imageRetryKey{}).(func(string)); ok {
		tell(why)
	}
}

// settledPods is pods as the waits judge them: a container whose failed image fetch will be tried again reads as
// one that is still being created, so only a fetch that failed for good is a failure.
func (c *Client) settledPods(ctx context.Context, namespace string, pods []corev1.Pod) []corev1.Pod {
	settled, why := make([]corev1.Pod, 0, len(pods)), ""
	for i := range pods {
		pod := &pods[i]
		if fetching := c.fetchesAgain(ctx, namespace, pod); len(fetching) > 0 {
			pod = pod.DeepCopy()
			for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
				for j := range statuses {
					if fetching[statuses[j].Name] {
						why = statuses[j].State.Waiting.Reason + ": " + statuses[j].State.Waiting.Message
						statuses[j].State.Waiting = &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}
					}
				}
			}
		}
		settled = append(settled, *pod)
	}
	TellImageRetry(ctx, why)
	return settled
}

// fetchesAgain names the pod's containers whose image fetch failed but not yet for good.
func (c *Client) fetchesAgain(ctx context.Context, namespace string, pod *corev1.Pod) map[string]bool {
	var again map[string]bool
	var events []corev1.Event
	for _, status := range allStatuses(pod) {
		if status.State.Waiting == nil || !fetchReasons[status.State.Waiting.Reason] {
			continue
		}
		if again == nil {
			again, events = map[string]bool{}, c.podEvents(ctx, namespace, pod.Name, eventFailed)
		}
		if !fetchGivenUp(pod, status.Name, events, time.Now()) {
			again[status.Name] = true
		}
	}
	return again
}

// fetchGivenUp counts the container's failed fetches in the pod's events. Without any, a cluster that lost or
// refuses them, the pod's age bounds the wait.
func fetchGivenUp(pod *corev1.Pod, container string, events []corev1.Event, now time.Time) bool {
	failures, last := 0, corev1.Event{}
	for _, event := range events {
		path := event.InvolvedObject.FieldPath
		if event.InvolvedObject.Name != pod.Name || !strings.HasPrefix(event.Message, failedToPullPrefix) ||
			(path != "" && !strings.HasSuffix(path, "{"+container+"}")) {
			continue
		}
		failures += max(int(event.Count), 1) // the same message again is the same event with a higher count
		if !event.LastTimestamp.Before(&last.LastTimestamp) {
			last = event
		}
	}
	if failures == 0 {
		started := pod.CreationTimestamp
		if pod.Status.StartTime != nil {
			started = *pod.Status.StartTime
		}
		return now.Sub(started.Time) >= noEventsPatience
	}
	if imagepull.Refused(last.Message) {
		return failures >= refusedFetches
	}
	return failures >= silentFetches
}

// podEvents lists one pod's events of a reason. A cluster that refuses the read leaves the wait to its own limit
// rather than failing it.
func (c *Client) podEvents(ctx context.Context, namespace, pod, reason string) []corev1.Event {
	list, err := c.clientset.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{
		FieldSelector: "involvedObject.kind=Pod,involvedObject.name=" + pod + ",reason=" + reason,
	})
	if err != nil {
		log.Printf("read the %s events of %s/%s: %v", reason, namespace, pod, err)
		return nil
	}
	return list.Items
}
