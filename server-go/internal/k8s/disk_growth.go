package k8s

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The conditions Kubernetes puts on a claim whose expansion failed: on the server, or before it got there.
const (
	nodeResizeError       corev1.PersistentVolumeClaimConditionType = "NodeResizeError"
	controllerResizeError corev1.PersistentVolumeClaimConditionType = "ControllerResizeError"
)

// DiskGrowthFailed reports whether any claim the selector matches carries a failed expansion. The kubelet
// keeps trying, so the answer turns false by itself once the server has room (EXC-1191).
func (c *Client) DiskGrowthFailed(ctx context.Context, namespace, selector string) (bool, error) {
	claims, err := c.clientset.CoreV1().PersistentVolumeClaims(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return false, fmt.Errorf("list the claims of %s: %w", namespace, err)
	}
	for i := range claims.Items {
		for _, condition := range claims.Items[i].Status.Conditions {
			failed := condition.Type == nodeResizeError || condition.Type == controllerResizeError
			if failed && condition.Status == corev1.ConditionTrue {
				return true, nil
			}
		}
	}
	return false, nil
}
