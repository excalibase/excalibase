package k8s

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// ContainerLabelKey marks every namespace of one project container (the apps
// namespace and each database's own). The fence keys on it, never on a list of
// namespace names, so a database added later is covered without a policy edit.
// A tenant cannot write namespace labels, so it cannot be spoofed.
const ContainerLabelKey = "excalibase.io/container"

const databaseOwnAppsPolicy = "database-from-own-apps"

var (
	// ErrContainerRequired refuses a namespace that names no project container.
	ErrContainerRequired = errors.New("namespace needs a project container id")
	// ErrNamespaceOtherContainer refuses to move a namespace to another container.
	ErrNamespaceOtherContainer = errors.New("namespace belongs to another project container")

	containerLabelValue = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,63}$`)
)

func validateContainerID(containerID string) error {
	if !containerLabelValue.MatchString(containerID) {
		return ErrContainerRequired
	}
	return nil
}

// CreateDatabaseNamespace makes the namespace one database of a project
// container owns. It is fenced like every project namespace (default-deny,
// isolation, quota) and labelled with its container; one more policy admits
// the database ports to the app pods of the same container and nobody else, so
// a sibling database or another project's pods never reach it.
func (c *Client) CreateDatabaseNamespace(ctx context.Context, name, orgID, containerID string) error {
	if err := validateContainerID(containerID); err != nil {
		return err
	}
	labels, err := ProjectNamespaceLabels(orgID)
	if err != nil {
		return err
	}
	labels[ContainerLabelKey] = containerID
	if err := c.createFencedNamespace(ctx, name, labels); err != nil {
		return err
	}
	return c.ensureDatabaseOwnAppsPolicy(ctx, name, containerID)
}

// SetNamespaceContainer labels an existing namespace (a legacy project's, or a
// project's apps namespace) as part of its container. Labelling twice is a
// no-op; moving a namespace to another container is refused.
func (c *Client) SetNamespaceContainer(ctx context.Context, name, containerID string) error {
	if err := validateContainerID(containerID); err != nil {
		return err
	}
	namespaces := c.clientset.CoreV1().Namespaces()
	current, err := namespaces.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read namespace %s: %w", name, err)
	}
	switch have := current.Labels[ContainerLabelKey]; have {
	case containerID:
		return nil
	case "":
	default:
		return fmt.Errorf("namespace %s: %w", name, ErrNamespaceOtherContainer)
	}
	updated := current.DeepCopy()
	if updated.Labels == nil {
		updated.Labels = map[string]string{}
	}
	updated.Labels[ContainerLabelKey] = containerID
	if _, err := namespaces.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("label namespace %s: %w", name, err)
	}
	return nil
}

func (c *Client) ensureDatabaseOwnAppsPolicy(ctx context.Context, namespace, containerID string) error {
	if err := c.applyNetworkPolicy(ctx, buildDatabaseOwnAppsPolicy(namespace, containerID)); err != nil {
		return fmt.Errorf("apply namespace policy %s: %w", databaseOwnAppsPolicy, err)
	}
	return nil
}

// buildDatabaseOwnAppsPolicy opens the database ports to app pods from the
// namespaces of this container only. Apps are named by pod label because the
// isolation policy deliberately leaves them out of its same-namespace allow.
func buildDatabaseOwnAppsPolicy(namespace, containerID string) *networkingv1.NetworkPolicy {
	tcp := corev1.ProtocolTCP
	port := func(number int) networkingv1.NetworkPolicyPort {
		value := intstr.FromInt32(int32(number))
		return networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &value}
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: namespacePolicyMeta(namespace, databaseOwnAppsPolicy),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{ContainerLabelKey: containerID}},
					PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{componentLabelKey: appComponentLabel}},
				}},
				Ports: []networkingv1.NetworkPolicyPort{port(postgresPortNumber), port(mysqlPortNumber)},
			}},
		},
	}
}
