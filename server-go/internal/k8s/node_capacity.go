package k8s

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// GetNodeCapacity is GetClusterCapacity's reading of one server: the node, and
// only the pods on it, so its cost does not grow with the cluster.
func (c *Client) GetNodeCapacity(ctx context.Context, name string) (NodeCapacity, error) {
	node, err := c.clientset.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return NodeCapacity{}, fmt.Errorf("read node %s: %w", name, err)
	}
	if node.Spec.Unschedulable {
		return NodeCapacity{}, fmt.Errorf("node %s takes no more pods", name)
	}
	capacity := ClusterCapacity{Nodes: []NodeCapacity{{
		Name: node.Name, Labels: node.Labels,
		AllocatableCPUMilli: node.Status.Allocatable.Cpu().MilliValue(),
		AllocatableMemBytes: node.Status.Allocatable.Memory().Value(),
		AllocatablePods:     node.Status.Allocatable.Pods().Value(),
		Tainted:             repelsUntoleratedPods(node.Spec.Taints),
	}}}
	opts := metav1.ListOptions{FieldSelector: "spec.nodeName=" + name, Limit: podListPage}
	for {
		pods, err := c.clientset.CoreV1().Pods("").List(ctx, opts)
		if err != nil {
			return NodeCapacity{}, fmt.Errorf("list the pods on %s: %w", name, err)
		}
		for i := range pods.Items {
			// Counted only when the pod is this node's.
			addPodRequest(&capacity, map[string]int{name: 0}, &pods.Items[i])
		}
		if pods.Continue == "" {
			return capacity.Nodes[0], nil
		}
		opts.Continue = pods.Continue
	}
}
