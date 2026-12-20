package k8s

import (
	"context"
	"fmt"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const diskJobEgressPolicy = "app-disk-job-no-egress"

// buildDiskJobEgressPolicy denies every outgoing connection of the app-disk Jobs' pods (probe, copy, init, held-backup
// reader): none of them needs the network, since the reader's data leaves through exec and the others only touch the
// mounted claims. A policy that selects a pod and lists no egress rule allows nothing out.
func buildDiskJobEgressPolicy(namespace string) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		ObjectMeta: namespacePolicyMeta(namespace, diskJobEgressPolicy),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key: diskJobLabel, Operator: metav1.LabelSelectorOpExists,
			}}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
		},
	}
}

// ensureDiskJobEgressPolicy makes the policy before a disk Job starts, so a namespace made before it existed is
// fenced too.
func (c *Client) ensureDiskJobEgressPolicy(ctx context.Context, namespace string) error {
	if err := c.applyNetworkPolicy(ctx, buildDiskJobEgressPolicy(namespace)); err != nil {
		return fmt.Errorf("%w: fence the disk jobs from the network: %w", ErrAppDiskJob, err)
	}
	return nil
}
