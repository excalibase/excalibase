package k8s

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DenoRuntimePods names the runtime's pods and whether each takes calls, for the log of a call that failed.
func (c *Client) DenoRuntimePods(ctx context.Context, namespace string) ([]string, error) {
	pods, err := c.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "app=" + denoRuntimeName})
	if err != nil {
		return nil, fmt.Errorf("list the runtime's pods: %w", err)
	}
	named := make([]string, 0, len(pods.Items))
	for i := range pods.Items {
		pod := &pods.Items[i]
		state := " not ready"
		if takesCalls(pod) {
			state = " ready"
		}
		if pod.DeletionTimestamp != nil {
			state = " stopping"
		}
		named = append(named, pod.Name+state)
	}
	return named, nil
}
