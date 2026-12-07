package k8s

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

const (
	testDatabaseNamespace = "org1-proj-db2"
	testContainerID       = "prj-aaaaaaaaaaaa"
	otherContainerID      = "prj-bbbbbbbbbbbb"
)

func newDatabaseNamespace(t *testing.T, c *Client, namespace, containerID string) {
	t.Helper()
	if err := c.CreateDatabaseNamespace(context.Background(), namespace, "org1", containerID); err != nil {
		t.Fatalf("CreateDatabaseNamespace: %v", err)
	}
}

func getPolicy(t *testing.T, c *Client, namespace, name string) *networkingv1.NetworkPolicy {
	t.Helper()
	policy, err := c.clientset.NetworkingV1().NetworkPolicies(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("policy %s/%s: %v", namespace, name, err)
	}
	return policy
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

func TestCreateContainerNamespaceLabelsTheAppsNamespaceAtCreation(t *testing.T) {
	c := newFakeClient()
	if err := c.CreateContainerNamespace(context.Background(), "org1-prj-apps", "org1", testContainerID); err != nil {
		t.Fatal(err)
	}
	ns, _ := c.clientset.CoreV1().Namespaces().Get(context.Background(), "org1-prj-apps", metav1.GetOptions{})
	if ns.Labels[ContainerLabelKey] != testContainerID || ns.Labels["excalibase.io/type"] != "project" {
		t.Errorf("labels = %v", ns.Labels)
	}
	for _, name := range []string{namespaceDefaultDenyPolicy, namespaceIsolationPolicy} {
		getPolicy(t, c, "org1-prj-apps", name)
	}
	list, _ := c.clientset.NetworkingV1().NetworkPolicies("org1-prj-apps").List(context.Background(), metav1.ListOptions{})
	if len(list.Items) != 2 {
		t.Errorf("an apps namespace holds no database, so it opens no database port: %d policies", len(list.Items))
	}
}

func TestContainerNamespacesRefuseABadContainerOrOrg(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	for _, bad := range []string{"", "proj-abc", "prj-AAAAAAAAAAAA", "prj-aaaa", "prj-aaaaaaaaaaaa/x"} {
		if err := c.CreateDatabaseNamespace(ctx, testDatabaseNamespace, "org1", bad); !errors.Is(err, ErrContainerRequired) {
			t.Errorf("database namespace, container %q: err = %v", bad, err)
		}
		if err := c.CreateContainerNamespace(ctx, testDatabaseNamespace, "org1", bad); !errors.Is(err, ErrContainerRequired) {
			t.Errorf("container namespace, container %q: err = %v", bad, err)
		}
	}
	if err := c.CreateDatabaseNamespace(ctx, testDatabaseNamespace, "", testContainerID); !errors.Is(err, ErrProjectOrgRequired) {
		t.Errorf("no org: err = %v, want ErrProjectOrgRequired", err)
	}
	if exists, _ := c.NamespaceExists(ctx, testDatabaseNamespace); exists {
		t.Error("a refused create must leave no namespace behind")
	}
}

func TestDatabaseNamespaceHasDefaultDenyIsolationAndQuota(t *testing.T) {
	c := newFakeClient()
	newDatabaseNamespace(t, c, testDatabaseNamespace, testContainerID)
	for _, name := range []string{namespaceDefaultDenyPolicy, namespaceIsolationPolicy, databasePostgresAppsPolicy, databaseMySQLAppsPolicy} {
		getPolicy(t, c, testDatabaseNamespace, name)
	}
	if _, err := c.clientset.CoreV1().ResourceQuotas(testDatabaseNamespace).Get(context.Background(), namespaceQuotaName, metav1.GetOptions{}); err != nil {
		t.Errorf("quota missing: %v", err)
	}
}

func TestDatabaseIngressAdmitsOnlySameContainerAppPods(t *testing.T) {
	c := newFakeClient()
	newDatabaseNamespace(t, c, testDatabaseNamespace, testContainerID)
	cases := []struct {
		policy string
		pods   map[string]string
		ports  []int32
	}{
		// DocumentDB is a CNPG instance too: its clients speak to the gateway on 10260.
		{databasePostgresAppsPolicy, databasePodLabels(), []int32{5432, 10260}},
		{databaseMySQLAppsPolicy, mysqlPodLabels(), []int32{3306}},
	}
	for _, tc := range cases {
		assertOwnAppsPolicy(t, getPolicy(t, c, testDatabaseNamespace, tc.policy), tc.pods, tc.ports)
	}
}

func assertOwnAppsPolicy(t *testing.T, policy *networkingv1.NetworkPolicy, pods map[string]string, ports []int32) {
	t.Helper()
	name := policy.Name
	if !maps.Equal(policy.Spec.PodSelector.MatchLabels, pods) || len(policy.Spec.PodSelector.MatchExpressions) != 0 {
		t.Errorf("%s must protect exactly the database pods %v, got %+v", name, pods, policy.Spec.PodSelector)
	}
	if len(policy.Spec.Ingress) != 1 || len(policy.Spec.Ingress[0].From) != 1 {
		t.Fatalf("%s: want one rule, one peer, got %+v", name, policy.Spec.Ingress)
	}
	rule := policy.Spec.Ingress[0]
	var opened []int32
	for _, port := range rule.Ports {
		if port.Protocol == nil || *port.Protocol != corev1.ProtocolTCP || port.EndPort != nil || port.Port == nil {
			t.Errorf("%s: every port is one TCP port, got %+v", name, port)
			continue
		}
		opened = append(opened, port.Port.IntVal)
	}
	if !slices.Equal(opened, ports) {
		t.Errorf("%s opens ports %v, want exactly %v", name, opened, ports)
	}
	peer := rule.From[0]
	if got := peer.NamespaceSelector.MatchLabels; len(got) != 1 || got[ContainerLabelKey] != testContainerID || len(peer.NamespaceSelector.MatchExpressions) != 0 {
		t.Errorf("%s: namespace selector must match this container only, got %+v", name, peer.NamespaceSelector)
	}
	if got := peer.PodSelector.MatchLabels; len(got) != 1 || got[componentLabelKey] != appComponentLabel {
		t.Errorf("%s: pod selector must match app pods only, got %v", name, got)
	}
	expressions := peer.PodSelector.MatchExpressions
	if len(expressions) != 1 || expressions[0].Key != previewLabelKey || expressions[0].Operator != metav1.LabelSelectorOpDoesNotExist {
		t.Errorf("%s: a preview app must be left out, got %+v", name, expressions)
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
	for _, name := range []string{databasePostgresAppsPolicy, databaseMySQLAppsPolicy} {
		policy := getPolicy(t, c, "org1-dbB", name)
		if got := policy.Spec.Ingress[0].From[0].NamespaceSelector.MatchLabels[ContainerLabelKey]; got != otherContainerID {
			t.Errorf("%s: B's database admits container %q, want only %q", name, got, otherContainerID)
		}
	}
}

func TestDatabaseNamespacePolicyConvergesOnRetry(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	for range 2 {
		if err := c.ensureDatabaseOwnAppsPolicies(ctx, testDatabaseNamespace, testContainerID); err != nil {
			t.Fatalf("ensure must be repeatable: %v", err)
		}
	}
}

func TestDatabaseOwnAppsPoliciesGolden(t *testing.T) {
	var rendered string
	for _, policy := range databaseOwnAppsPolicies("org1-db2", testContainerID) {
		encoded, err := yaml.Marshal(policy)
		if err != nil {
			t.Fatalf("encode %s: %v", policy.Name, err)
		}
		rendered += "---\n" + string(encoded)
	}
	assertGoldenAt(t, "testdata/namespace_policies/database-from-own-apps.yaml", rendered)
}
