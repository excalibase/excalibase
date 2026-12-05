package k8s

import (
	"context"
	"errors"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	testDatabaseNamespace = "org1-proj-db2"
	testContainerID       = "prj-aaaa"
	otherContainerID      = "prj-bbbb"
)

func newDatabaseNamespace(t *testing.T, c *Client, namespace, containerID string) {
	t.Helper()
	if err := c.CreateDatabaseNamespace(context.Background(), namespace, "org1", containerID); err != nil {
		t.Fatalf("CreateDatabaseNamespace: %v", err)
	}
}

func TestCreateDatabaseNamespaceCarriesContainerLabel(t *testing.T) {
	c := newFakeClient()
	newDatabaseNamespace(t, c, testDatabaseNamespace, testContainerID)

	ns, err := c.clientset.CoreV1().Namespaces().Get(context.Background(), testDatabaseNamespace, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("namespace missing: %v", err)
	}
	if got := ns.Labels[ContainerLabelKey]; got != testContainerID {
		t.Errorf("container label = %q, want %q", got, testContainerID)
	}
	if ns.Labels["excalibase.io/org"] != "org1" || ns.Labels["excalibase.io/type"] != "project" {
		t.Errorf("a database namespace is fenced like a project namespace, labels = %v", ns.Labels)
	}
}

func TestCreateDatabaseNamespaceRefusesWithoutContainerOrOrg(t *testing.T) {
	c := newFakeClient()
	if err := c.CreateDatabaseNamespace(context.Background(), testDatabaseNamespace, "org1", ""); !errors.Is(err, ErrContainerRequired) {
		t.Errorf("no container: err = %v, want ErrContainerRequired", err)
	}
	if err := c.CreateDatabaseNamespace(context.Background(), testDatabaseNamespace, "", testContainerID); !errors.Is(err, ErrProjectOrgRequired) {
		t.Errorf("no org: err = %v, want ErrProjectOrgRequired", err)
	}
	if exists, _ := c.NamespaceExists(context.Background(), testDatabaseNamespace); exists {
		t.Error("a refused create must leave no namespace behind")
	}
}

func TestDatabaseNamespaceHasDefaultDenyIsolationAndQuota(t *testing.T) {
	c := newFakeClient()
	newDatabaseNamespace(t, c, testDatabaseNamespace, testContainerID)
	ctx := context.Background()
	policies := c.clientset.NetworkingV1().NetworkPolicies(testDatabaseNamespace)
	for _, name := range []string{namespaceDefaultDenyPolicy, namespaceIsolationPolicy, databaseOwnAppsPolicy} {
		if _, err := policies.Get(ctx, name, metav1.GetOptions{}); err != nil {
			t.Errorf("policy %s missing: %v", name, err)
		}
	}
	if _, err := c.clientset.CoreV1().ResourceQuotas(testDatabaseNamespace).Get(ctx, namespaceQuotaName, metav1.GetOptions{}); err != nil {
		t.Errorf("quota missing: %v", err)
	}
}

func TestDatabaseIngressAdmitsOnlySameContainerAppPods(t *testing.T) {
	c := newFakeClient()
	newDatabaseNamespace(t, c, testDatabaseNamespace, testContainerID)
	policy, err := c.clientset.NetworkingV1().NetworkPolicies(testDatabaseNamespace).Get(context.Background(), databaseOwnAppsPolicy, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(policy.Spec.Ingress) != 1 || len(policy.Spec.Ingress[0].From) != 1 {
		t.Fatalf("want one rule with one peer, got %+v", policy.Spec.Ingress)
	}
	peer := policy.Spec.Ingress[0].From[0]
	if got := peer.NamespaceSelector.MatchLabels; len(got) != 1 || got[ContainerLabelKey] != testContainerID {
		t.Errorf("namespace selector must match this container only, got %v", got)
	}
	if got := peer.PodSelector.MatchLabels; len(got) != 1 || got[componentLabelKey] != appComponentLabel {
		t.Errorf("pod selector must match app pods only, got %v", got)
	}
	ports := map[int32]bool{}
	for _, port := range policy.Spec.Ingress[0].Ports {
		ports[port.Port.IntVal] = true
	}
	if len(ports) != 2 || !ports[int32(postgresPortNumber)] || !ports[int32(mysqlPortNumber)] {
		t.Errorf("only the database ports may be opened, got %v", ports)
	}
	if policy.Spec.PolicyTypes[0] != networkingv1.PolicyTypeIngress {
		t.Errorf("policy types = %v", policy.Spec.PolicyTypes)
	}
}

// A database namespace admits no pod of another database namespace: every peer
// in every policy is the namespace itself, a system namespace, or an APP pod
// of its own container. A sibling database's pods are none of those.
func TestDatabaseNamespacesCannotReachEachOther(t *testing.T) {
	c := newFakeClient()
	newDatabaseNamespace(t, c, "org1-db1", testContainerID)
	newDatabaseNamespace(t, c, "org1-db2", testContainerID)
	list, err := c.clientset.NetworkingV1().NetworkPolicies("org1-db2").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range list.Items {
		for _, rule := range policy.Spec.Ingress {
			for _, peer := range rule.From {
				if problem := fencePeerProblem(peer); problem != "" {
					t.Errorf("policy %s: %s", policy.Name, problem)
				}
			}
		}
	}
}

// fencePeerProblem names why a peer would let another database's pods in, or "".
func fencePeerProblem(peer networkingv1.NetworkPolicyPeer) string {
	if peer.NamespaceSelector == nil {
		return ""
	}
	name := peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"]
	switch {
	case name == platformNamespace() || name == "cnpg-system" || name == "moco-system" || name == "monitoring":
		return ""
	case name == "org1-db1":
		return "names the sibling namespace"
	case peer.PodSelector == nil || peer.PodSelector.MatchLabels[componentLabelKey] != appComponentLabel:
		return "admits non-app pods of another namespace"
	}
	return ""
}

func TestDatabaseNamespaceOfProjectBIsNotOpenedToProjectAApps(t *testing.T) {
	c := newFakeClient()
	newDatabaseNamespace(t, c, "org1-dbA", testContainerID)
	newDatabaseNamespace(t, c, "org1-dbB", otherContainerID)
	policy, err := c.clientset.NetworkingV1().NetworkPolicies("org1-dbB").Get(context.Background(), databaseOwnAppsPolicy, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := policy.Spec.Ingress[0].From[0].NamespaceSelector.MatchLabels[ContainerLabelKey]; got != otherContainerID {
		t.Errorf("B's database admits container %q, want only %q", got, otherContainerID)
	}
}

func TestDatabaseNamespacePolicyConvergesOnRetry(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	if err := c.ensureDatabaseOwnAppsPolicy(ctx, testDatabaseNamespace, testContainerID); err != nil {
		t.Fatal(err)
	}
	if err := c.ensureDatabaseOwnAppsPolicy(ctx, testDatabaseNamespace, testContainerID); err != nil {
		t.Errorf("second ensure must be a no-op, got %v", err)
	}
}

func TestSetNamespaceContainerLabelsAnExistingNamespace(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	if err := c.CreateProjectNamespace(ctx, "org1-legacy", "org1"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetNamespaceContainer(ctx, "org1-legacy", testContainerID); err != nil {
		t.Fatal(err)
	}
	ns, _ := c.clientset.CoreV1().Namespaces().Get(ctx, "org1-legacy", metav1.GetOptions{})
	if ns.Labels[ContainerLabelKey] != testContainerID || ns.Labels["excalibase.io/org"] != "org1" {
		t.Errorf("labels = %v", ns.Labels)
	}
	if err := c.SetNamespaceContainer(ctx, "org1-legacy", ""); !errors.Is(err, ErrContainerRequired) {
		t.Errorf("empty container: err = %v", err)
	}
	if err := c.SetNamespaceContainer(ctx, "org1-missing", testContainerID); err == nil {
		t.Error("a missing namespace must be an error, not a silent success")
	}
}

func TestSetNamespaceContainerRefusesToMoveANamespaceBetweenContainers(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	if err := c.CreateProjectNamespace(ctx, "org1-legacy", "org1"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetNamespaceContainer(ctx, "org1-legacy", testContainerID); err != nil {
		t.Fatal(err)
	}
	if err := c.SetNamespaceContainer(ctx, "org1-legacy", otherContainerID); !errors.Is(err, ErrNamespaceOtherContainer) {
		t.Errorf("relabel to another container: err = %v, want ErrNamespaceOtherContainer", err)
	}
}
