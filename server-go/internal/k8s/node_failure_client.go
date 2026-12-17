package k8s

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// WithNodeFailureToleration makes the pods this client creates for tenants (database
// instances, the Deno runtime, git build Jobs) leave a node that is not ready or
// unreachable after seconds instead of Kubernetes' 300. Zero keeps the default.
func (c *Client) WithNodeFailureToleration(seconds int) *Client {
	configured := *c
	configured.nodeFailureSeconds = seconds
	return &configured
}

// withClusterTolerations returns obj with the node failure tolerations in a CNPG
// cluster's spec.affinity; any other object, or a client with the setting off, is
// returned as it is. The object passed in is not changed.
func (c *Client) withClusterTolerations(gvr schema.GroupVersionResource, obj *unstructured.Unstructured) *unstructured.Unstructured {
	if gvr != CNPGClusterGVR || c.nodeFailureSeconds <= 0 || obj == nil {
		return obj
	}
	updated := obj.DeepCopy()
	affinity, _, _ := unstructured.NestedMap(updated.Object, "spec", affinityField)
	if affinity == nil {
		affinity = map[string]any{}
	}
	var kept []any
	existing, _ := affinity[tolerationsField].([]any)
	for _, item := range existing {
		if entry, ok := item.(map[string]any); ok && (entry["key"] == corev1.TaintNodeNotReady || entry["key"] == corev1.TaintNodeUnreachable) {
			continue
		}
		kept = append(kept, item)
	}
	for _, toleration := range nodeFailureTolerations(c.nodeFailureSeconds) {
		kept = append(kept, map[string]any{
			"key": toleration.Key, "operator": string(toleration.Operator), "effect": string(toleration.Effect),
			"tolerationSeconds": *toleration.TolerationSeconds,
		})
	}
	affinity[tolerationsField] = kept
	_ = unstructured.SetNestedMap(updated.Object, affinity, "spec", affinityField)
	return updated
}

// NodeFailureTolerationSeconds is the setting WithNodeFailureToleration made.
func (c *Client) NodeFailureTolerationSeconds() int { return c.nodeFailureSeconds }

const (
	affinityField    = "affinity"
	tolerationsField = "tolerations"
)
