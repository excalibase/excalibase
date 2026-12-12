package k8s

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"
)

const bastionTestPlatform = "excalibase-platform"

// endpoint is one side of a connection: a pod's namespace (by its labels) and the pod's labels.
type endpoint struct {
	namespace map[string]string
	pod       map[string]string
}

func platformPod(podLabels map[string]string) endpoint {
	return endpoint{namespace: map[string]string{namespaceNameLabel: bastionTestPlatform}, pod: podLabels}
}

func bastionPod() endpoint { return platformPod(map[string]string{"app": "ssh-bastion"}) }

func tenantPod(name string, podLabels map[string]string) endpoint {
	return endpoint{namespace: map[string]string{namespaceNameLabel: name}, pod: podLabels}
}

var (
	postgresInstance = map[string]string{"cnpg.io/cluster": "proj-x", "cnpg.io/podRole": "instance"}
	mysqlInstance    = map[string]string{"app.kubernetes.io/created-by": "moco", "app.kubernetes.io/name": "mysql", "app.kubernetes.io/instance": "proj-x"}
	edgeFunctions    = map[string]string{"excalibase.io/component": "edgefn"}
	appWithDBLabels  = map[string]string{"excalibase.io/component": "app", "cnpg.io/podRole": "instance"}
)

func selectorMatches(t *testing.T, selector *metav1.LabelSelector, set map[string]string) bool {
	t.Helper()
	compiled, err := metav1.LabelSelectorAsSelector(selector)
	if err != nil {
		t.Fatalf("selector %+v: %v", selector, err)
	}
	return compiled.Matches(labels.Set(set))
}

func peerAdmits(t *testing.T, peer networkingv1.NetworkPolicyPeer, policyNamespace string, from endpoint) bool {
	t.Helper()
	if peer.IPBlock != nil {
		return false
	}
	if peer.NamespaceSelector == nil {
		if from.namespace[namespaceNameLabel] != policyNamespace {
			return false
		}
	} else if !selectorMatches(t, peer.NamespaceSelector, from.namespace) {
		return false
	}
	return peer.PodSelector == nil || selectorMatches(t, peer.PodSelector, from.pod)
}

func portAdmits(ports []networkingv1.NetworkPolicyPort, port int) bool {
	if len(ports) == 0 {
		return true
	}
	for _, opened := range ports {
		if opened.Port != nil && opened.Port.IntValue() == port && opened.Protocol != nil && *opened.Protocol == corev1.ProtocolTCP {
			return true
		}
	}
	return false
}

// ingressAdmits evaluates a namespace's policies as Kubernetes does: a pod no
// ingress policy selects is open, and a selected pod takes what any selecting
// policy allows.
func ingressAdmits(t *testing.T, policies []networkingv1.NetworkPolicy, from, to endpoint, port int) bool {
	t.Helper()
	isolated := false
	for _, policy := range policies {
		if !selectorMatches(t, &policy.Spec.PodSelector, to.pod) {
			continue
		}
		isolated = true
		if policyAdmits(t, policy, from, to.namespace[namespaceNameLabel], port) {
			return true
		}
	}
	return !isolated
}

func policyAdmits(t *testing.T, policy networkingv1.NetworkPolicy, from endpoint, toNamespace string, port int) bool {
	t.Helper()
	for _, rule := range policy.Spec.Ingress {
		if portAdmits(rule.Ports, port) && ruleAdmits(t, rule, from, toNamespace) {
			return true
		}
	}
	return false
}

func ruleAdmits(t *testing.T, rule networkingv1.NetworkPolicyIngressRule, from endpoint, toNamespace string) bool {
	t.Helper()
	if len(rule.From) == 0 {
		return true
	}
	for _, peer := range rule.From {
		if peerAdmits(t, peer, toNamespace, from) {
			return true
		}
	}
	return false
}

func namespacePolicies(t *testing.T, c *Client, namespace string) []networkingv1.NetworkPolicy {
	t.Helper()
	list, err := c.clientset.NetworkingV1().NetworkPolicies(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return list.Items
}

func newBastionClient(t *testing.T) *Client {
	t.Helper()
	t.Setenv("POD_NAMESPACE", bastionTestPlatform)
	return newFakeClient().WithSSHBastion(true)
}

type reach struct {
	name string
	from endpoint
	to   map[string]string
	port int
	want bool
}

func bastionReaches() []reach {
	provisioning := platformPod(map[string]string{"app": "provisioning"})
	return []reach{
		{"bastion to postgres", bastionPod(), postgresInstance, 5432, true},
		{"bastion to the documentdb gateway", bastionPod(), postgresInstance, 10260, true},
		{"bastion to mysql", bastionPod(), mysqlInstance, 3306, true},
		{"bastion to postgres on another port", bastionPod(), postgresInstance, 8000, false},
		{"bastion to mysql's admin port", bastionPod(), mysqlInstance, 33062, false},
		{"bastion to postgres's port on mysql", bastionPod(), mysqlInstance, 5432, false},
		{"bastion to edge functions", bastionPod(), edgeFunctions, 8000, false},
		{"bastion to edge functions on 5432", bastionPod(), edgeFunctions, 5432, false},
		{"bastion to an unlabelled pod", bastionPod(), map[string]string{}, 5432, false},
		{"bastion to an app that wears database labels", bastionPod(), appWithDBLabels, 5432, false},
		{"another platform pod keeps edge functions", provisioning, edgeFunctions, 8000, true},
		{"another platform pod keeps postgres", provisioning, postgresInstance, 5432, true},
		{"a pod wearing the bastion's label in another namespace", tenantPod("org2-proj", map[string]string{"app": "ssh-bastion"}), postgresInstance, 5432, false},
	}
}

func assertReaches(t *testing.T, policies []networkingv1.NetworkPolicy, namespace string, cases []reach) {
	t.Helper()
	for _, tc := range cases {
		if got := ingressAdmits(t, policies, tc.from, tenantPod(namespace, tc.to), tc.port); got != tc.want {
			t.Errorf("%s (%d): admitted = %v, want %v", tc.name, tc.port, got, tc.want)
		}
	}
}

// With sshbastion on, a project namespace admits the bastion to its database
// pods on their database ports and nowhere else: the platform namespace's
// blanket allow no longer covers the bastion's pods.
func TestSSHBastionOn_ProjectNamespaceAdmitsTheBastionToDatabasePortsOnly(t *testing.T) {
	c := newBastionClient(t)
	if err := c.CreateProjectNamespace(context.Background(), "org1-proj", "org1"); err != nil {
		t.Fatal(err)
	}
	assertReaches(t, namespacePolicies(t, c, "org1-proj"), "org1-proj", bastionReaches())
}

func TestSSHBastionOn_DatabaseNamespaceAdmitsTheBastionToDatabasePortsOnly(t *testing.T) {
	c := newBastionClient(t)
	newDatabaseNamespace(t, c, testDatabaseNamespace, testContainerID)
	assertReaches(t, namespacePolicies(t, c, testDatabaseNamespace), testDatabaseNamespace, bastionReaches())
}

// The mutation guard for the evaluator: with the flag off the platform's blanket allow lets the bastion reach every pod.
func TestSSHBastionOff_ThePlatformAllowStillCoversEveryPlatformPod(t *testing.T) {
	t.Setenv("POD_NAMESPACE", bastionTestPlatform)
	c := newFakeClient()
	if err := c.CreateProjectNamespace(context.Background(), "org1-proj", "org1"); err != nil {
		t.Fatal(err)
	}
	policies := namespacePolicies(t, c, "org1-proj")
	if !ingressAdmits(t, policies, bastionPod(), tenantPod("org1-proj", edgeFunctions), 8000) {
		t.Error("with the flag off nothing narrows the platform namespace's allow")
	}
	for _, policy := range policies {
		if policy.Name == sshBastionPostgresPolicy || policy.Name == sshBastionMySQLPolicy {
			t.Errorf("flag off made %s", policy.Name)
		}
	}
}

func TestSSHBastionIngressPoliciesGolden(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "platform")
	var rendered string
	for _, policy := range namespaceFencePolicies("org1-proj", true) {
		encoded, err := yaml.Marshal(policy)
		if err != nil {
			t.Fatalf("encode %s: %v", policy.Name, err)
		}
		rendered += "---\n" + string(encoded)
	}
	assertGoldenAt(t, "testdata/namespace_policies/project-ssh-bastion.yaml", rendered)
}

// The fence the flag-off path renders is the one it always rendered.
func TestNamespaceFencePoliciesOffIsTheOldFence(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "platform")
	off := namespaceFencePolicies("org1-proj", false)
	want := []*networkingv1.NetworkPolicy{buildNamespaceDefaultDenyPolicy("org1-proj"), buildNamespaceIsolationPolicy("org1-proj")}
	got, _ := yaml.Marshal(off)
	expected, _ := yaml.Marshal(want)
	if string(got) != string(expected) {
		t.Errorf("flag-off fence changed:\n%s", got)
	}
}

func seedFencedNamespace(t *testing.T, c *Client, name string) {
	t.Helper()
	plain := *c
	plain.sshBastion = false
	if err := plain.CreateProjectNamespace(context.Background(), name, "org"); err != nil {
		t.Fatal(err)
	}
}

// A namespace made before the flag was on is narrowed by the boot backfill.
func TestSSHBastionOn_BackfillNarrowsNamespacesMadeBefore(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	t.Setenv("POD_NAMESPACE", bastionTestPlatform)
	client = client.WithSSHBastion(true)
	seedFencedNamespace(t, client, "org-fenced")
	if _, err := clientset.CoreV1().Namespaces().Create(context.Background(), namespaceWithLabels("org-open", projectLabels()), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.BackfillProjectAccess(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertReaches(t, namespacePolicies(t, client, "org-fenced"), "org-fenced", bastionReaches())
	// A namespace with no fence is left as it is: a lone allow would close its database pods to everyone else.
	if got := namespacePolicies(t, client, "org-open"); len(got) != 0 {
		t.Errorf("an unfenced namespace gained %d policies", len(got))
	}
}

func TestSSHBastionOn_RetryNarrowsWhatTheBackfillMissed(t *testing.T) {
	client, _, _ := newAccessClient(t, 1)
	t.Setenv("POD_NAMESPACE", bastionTestPlatform)
	client = client.WithSSHBastion(true)
	seedFencedNamespace(t, client, "org-fenced")
	if remaining := client.RetryProjectAccess(context.Background(), []string{"org-fenced"}, quickBackoff); len(remaining) != 0 {
		t.Fatal(remaining)
	}
	assertReaches(t, namespacePolicies(t, client, "org-fenced"), "org-fenced", bastionReaches())
}

func TestWithSSHBastion_LeavesTheOriginalUnchanged(t *testing.T) {
	original := newFakeClient()
	if on := original.WithSSHBastion(true); !on.sshBastion || original.sshBastion {
		t.Errorf("WithSSHBastion: copy %v, original %v", on.sshBastion, original.sshBastion)
	}
}

// The bastion's allows land before the isolation policy drops it from the
// platform allow, so a live tunnel into an existing namespace is never cut.
func TestSSHBastionOn_AllowsAreWrittenBeforeTheIsolationNarrows(t *testing.T) {
	client, _, _ := newAccessClient(t, 1)
	t.Setenv("POD_NAMESPACE", bastionTestPlatform)
	client = client.WithSSHBastion(true)
	seedFencedNamespace(t, client, "org-fenced")
	var order []string
	client.clientset.(interface {
		PrependReactor(verb, resource string, reaction k8stesting.ReactionFunc)
	}).PrependReactor("*", "networkpolicies", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if write, ok := action.(interface{ GetObject() runtime.Object }); ok {
			order = append(order, write.GetObject().(*networkingv1.NetworkPolicy).Name)
		}
		return false, nil, nil
	})
	if err := client.fenceForSSHBastion(context.Background(), "org-fenced"); err != nil {
		t.Fatal(err)
	}
	isolation := slices.Index(order, namespaceIsolationPolicy)
	for _, allow := range []string{sshBastionPostgresPolicy, sshBastionMySQLPolicy} {
		if at := slices.Index(order, allow); at < 0 || at > isolation {
			t.Errorf("%s written at %d, isolation at %d: %v", allow, at, isolation, order)
		}
	}
}
