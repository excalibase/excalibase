package k8s

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ClaimNodes is the servers a database's volumes are placed on. A sleeping
// database has no pod, but its volumes stay where they are and grow there
// (EXC-1191).
func (c *Client) ClaimNodes(ctx context.Context, namespace, clusterName string) (map[string]bool, error) {
	claims, err := c.clientset.CoreV1().PersistentVolumeClaims(namespace).List(ctx,
		metav1.ListOptions{LabelSelector: clusterVolumeSelector(clusterName)})
	if err != nil {
		return nil, fmt.Errorf("list the database's volumes: %w", err)
	}
	nodes := map[string]bool{}
	for i := range claims.Items {
		if node := claims.Items[i].Annotations[selectedNodeAnnotation]; node != "" {
			nodes[node] = true
		}
	}
	return nodes, nil
}
