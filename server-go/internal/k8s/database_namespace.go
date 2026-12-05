package k8s

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ContainerLabelKey marks every namespace of one project container (the apps
// namespace and each database's own). The fence keys on it, never on a list of
// namespace names, so a database added later is covered without a policy edit.
// A tenant cannot write namespace labels, so it cannot be spoofed.
const ContainerLabelKey = "excalibase.io/container"

const (
	databasePostgresAppsPolicy = "database-postgres-from-own-apps"
	databaseMySQLAppsPolicy    = "database-mysql-from-own-apps"
	// previewLabelKey marks a pull-request preview app's pods; a preview is
	// disposable and runs unreviewed code, so it never reaches a database.
	previewLabelKey = "excalibase.io/preview"
)

var (
	// ErrContainerRequired refuses a namespace that names no project container.
	ErrContainerRequired = errors.New("namespace needs a project container id")
)

func validateContainerID(containerID string) error {
	if !domain.IsContainerID(containerID) {
		return ErrContainerRequired
	}
	return nil
}

// CreateContainerNamespace makes the apps namespace of a project container:
// a project namespace that also carries the container label, so the ingress
// fence of the container's database namespaces can name its app pods. The
// label is set here, at creation, because provisioning may not relabel a
// namespace (the binding admission policy trusts excalibase.io/type for that).
func (c *Client) CreateContainerNamespace(ctx context.Context, name, orgID, containerID string) error {
	labels, err := containerNamespaceLabels(orgID, containerID)
	if err != nil {
		return err
	}
	return c.createFencedNamespace(ctx, name, labels)
}

// CreateDatabaseNamespace makes the namespace one database of a project
// container owns. It is fenced like every project namespace (default-deny,
// isolation, quota) and labelled with its container; two more policies admit
// the Postgres port to Postgres pods and the MySQL port to MySQL pods, from
// the app pods of the same container and nobody else, so a sibling database or
// another project's pods never reach it.
func (c *Client) CreateDatabaseNamespace(ctx context.Context, name, orgID, containerID string) error {
	labels, err := containerNamespaceLabels(orgID, containerID)
	if err != nil {
		return err
	}
	if err := c.createFencedNamespace(ctx, name, labels); err != nil {
		return err
	}
	return c.ensureDatabaseOwnAppsPolicies(ctx, name, containerID)
}

func containerNamespaceLabels(orgID, containerID string) (map[string]string, error) {
	if err := validateContainerID(containerID); err != nil {
		return nil, err
	}
	labels, err := ProjectNamespaceLabels(orgID)
	if err != nil {
		return nil, err
	}
	labels[ContainerLabelKey] = containerID
	return labels, nil
}

func (c *Client) ensureDatabaseOwnAppsPolicies(ctx context.Context, namespace, containerID string) error {
	for _, policy := range databaseOwnAppsPolicies(namespace, containerID) {
		if err := c.applyNetworkPolicy(ctx, policy); err != nil {
			return fmt.Errorf("apply namespace policy %s: %w", policy.Name, err)
		}
	}
	return nil
}

func databaseOwnAppsPolicies(namespace, containerID string) []*networkingv1.NetworkPolicy {
	return []*networkingv1.NetworkPolicy{
		buildDatabaseOwnAppsPolicy(namespace, containerID, databasePostgresAppsPolicy, databasePodLabels(), postgresPortNumber),
		buildDatabaseOwnAppsPolicy(namespace, containerID, databaseMySQLAppsPolicy, mysqlPodLabels(), mysqlPortNumber),
	}
}

// buildDatabaseOwnAppsPolicy opens one database port on one kind of database
// pod to the app pods (previews excluded) of this container's namespaces.
// Apps are named by pod label because the isolation policy deliberately leaves
// them out of its same-namespace allow; the pod selector keeps the port off
// every other pod in the namespace.
func buildDatabaseOwnAppsPolicy(namespace, containerID, name string, databasePods map[string]string, port int) *networkingv1.NetworkPolicy {
	tcp := corev1.ProtocolTCP
	value := intstr.FromInt32(int32(port))
	return &networkingv1.NetworkPolicy{
		ObjectMeta: namespacePolicyMeta(namespace, name),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: databasePods},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{ContainerLabelKey: containerID}},
					PodSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{componentLabelKey: appComponentLabel},
						MatchExpressions: []metav1.LabelSelectorRequirement{{
							Key: previewLabelKey, Operator: metav1.LabelSelectorOpDoesNotExist,
						}},
					},
				}},
				Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &value}},
			}},
		},
	}
}
