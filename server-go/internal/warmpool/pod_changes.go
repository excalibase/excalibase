package warmpool

import (
	"context"
	"log"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// WatchPod watches the one pod.
func (k KubePods) WatchPod(ctx context.Context, namespace, name string) (watch.Interface, error) {
	return k.client.CoreV1().Pods(namespace).Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + name})
}

// PodChanges watches the pod, so a wake sees each step as it happens. A watch
// that cannot be opened is logged and the caller polls.
func (k *KubeSteps) PodChanges(ctx context.Context, namespace, name string) (<-chan struct{}, func()) {
	watching, err := k.pods.WatchPod(ctx, namespace, name)
	if err != nil {
		log.Printf("WARN: serverless warm pool: watch pod %s, polling: %v", logsafe.Value(name), err)
		return nil, func() {}
	}
	changes := make(chan struct{}, 1)
	go func() {
		defer close(changes)
		for range watching.ResultChan() {
			select {
			case changes <- struct{}{}:
			default:
			}
		}
	}()
	return changes, watching.Stop
}
