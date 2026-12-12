package k8s

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// The SSH bastion (EXC-966) runs in the platform namespace with this label (the chart's ssh-bastion Deployment).
const (
	sshBastionPodLabelKey   = "app"
	sshBastionPodLabelValue = "ssh-bastion"
)

const (
	sshBastionPostgresPolicy = "database-postgres-from-ssh-bastion"
	sshBastionMySQLPolicy    = "database-mysql-from-ssh-bastion"
)

// WithSSHBastion returns a copy that fences project namespaces for the SSH
// bastion: its pods reach database pods on their database ports, and the
// platform namespace's blanket allow stops covering them. Off, the fence is
// exactly what it was before the bastion.
func (c *Client) WithSSHBastion(on bool) *Client {
	configured := *c
	configured.sshBastion = on
	return &configured
}

// namespaceFencePolicies are a project namespace's ingress policies, in the
// order they are applied: with the bastion on, its allows go in before the
// isolation policy drops it from the platform allow, so an existing namespace
// never closes the bastion out on the way.
func namespaceFencePolicies(namespace string, sshBastion bool) []*networkingv1.NetworkPolicy {
	if !sshBastion {
		return []*networkingv1.NetworkPolicy{buildNamespaceDefaultDenyPolicy(namespace), buildNamespaceIsolationPolicy(namespace)}
	}
	return []*networkingv1.NetworkPolicy{
		buildNamespaceDefaultDenyPolicy(namespace),
		buildSSHBastionIngressPolicy(namespace, sshBastionPostgresPolicy, databasePodLabels(), cnpgDatabasePorts()...),
		buildSSHBastionIngressPolicy(namespace, sshBastionMySQLPolicy, mysqlPodLabels(), mysqlPortNumber),
		withoutSSHBastion(buildNamespaceIsolationPolicy(namespace)),
	}
}

// buildSSHBastionIngressPolicy opens the given ports of one kind of database
// pod to the bastion's pods in the platform namespace. An app pod is never
// selected, whatever labels it wears: the allow would add to its edge-only fence.
func buildSSHBastionIngressPolicy(namespace, name string, databasePods map[string]string, ports ...int) *networkingv1.NetworkPolicy {
	tcp := corev1.ProtocolTCP
	opened := make([]networkingv1.NetworkPolicyPort, 0, len(ports))
	for _, port := range ports {
		value := intstr.FromInt32(int32(port))
		opened = append(opened, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &value})
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: namespacePolicyMeta(namespace, name),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: databasePods, MatchExpressions: ProjectPodsExceptApps().MatchExpressions},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: platformNamespaceSelector(),
					PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{sshBastionPodLabelKey: sshBastionPodLabelValue}},
				}},
				Ports: opened,
			}},
		},
	}
}

func platformNamespaceSelector() *metav1.LabelSelector {
	return &metav1.LabelSelector{MatchLabels: map[string]string{namespaceNameLabel: platformNamespace()}}
}

// withoutSSHBastion narrows the isolation policy's platform peer to every pod
// there but the bastion's, so the bastion reaches a project only through its own allows.
func withoutSSHBastion(policy *networkingv1.NetworkPolicy) *networkingv1.NetworkPolicy {
	narrowed := policy.DeepCopy()
	platform := platformNamespace()
	for i, peer := range narrowed.Spec.Ingress[0].From {
		if peer.NamespaceSelector != nil && peer.NamespaceSelector.MatchLabels[namespaceNameLabel] == platform {
			narrowed.Spec.Ingress[0].From[i].PodSelector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key: sshBastionPodLabelKey, Operator: metav1.LabelSelectorOpNotIn, Values: []string{sshBastionPodLabelValue},
			}}}
		}
	}
	return narrowed
}

// prepareProjectNamespace is the boot backfill's step for one namespace: bind
// provisioning there, then, with the bastion on, bring its fence to the current shape.
func (c *Client) prepareProjectNamespace(ctx context.Context, namespace string) error {
	if err := c.bindProjectAccess(ctx, namespace); err != nil {
		return err
	}
	return c.fenceForSSHBastion(ctx, namespace)
}

// fenceForSSHBastion applies the bastion's fence to a namespace that is fenced
// already. One with no isolation policy is left alone: an allow alone would
// select its database pods and close them to everyone but the bastion.
func (c *Client) fenceForSSHBastion(ctx context.Context, namespace string) error {
	if !c.sshBastion {
		return nil
	}
	_, err := c.clientset.NetworkingV1().NetworkPolicies(namespace).Get(ctx, namespaceIsolationPolicy, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read namespace policy %s in %s: %w", namespaceIsolationPolicy, namespace, err)
	}
	return c.ensureNamespaceIsolationPolicy(ctx, namespace)
}
