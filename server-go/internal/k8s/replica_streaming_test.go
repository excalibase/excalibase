package k8s

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func sourceCluster(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	return BuildPostgreSQLCluster(clusterOpts("srcproj01", "org-srcproj01"))
}

func TestStreamingRoleName_IsADistinctSafeRolePerReplica(t *testing.T) {
	a, errA := StreamingRoleName("ab12cd34ef")
	b, errB := StreamingRoleName("zz99yy88xx")
	if errA != nil || errB != nil || a == b || !strings.HasPrefix(a, "replica_") {
		t.Fatalf("%q %q %v %v", a, b, errA, errB)
	}
	for _, bad := range []string{"", "x y", "a;drop", "A\"B", strings.Repeat("a", 80)} {
		if _, err := StreamingRoleName(bad); err == nil {
			t.Errorf("%q gave a role name", bad)
		}
	}
}

func TestEnsureReplicaStreamingRole_AddsTheLoginAndTheHBALineOnceAndRemovesThem(t *testing.T) {
	cluster := sourceCluster(t)
	changed, err := EnsureReplicaStreamingRole(cluster, "replica_x1", "replica-x1-streaming")
	if err != nil || !changed {
		t.Fatalf("changed %v, %v", changed, err)
	}
	roles, _, _ := unstructured.NestedSlice(cluster.Object, "spec", "managed", "roles")
	if len(roles) != 1 {
		t.Fatalf("roles %v", roles)
	}
	role := roles[0].(map[string]interface{})
	if role["name"] != "replica_x1" || role["replication"] != true || role["login"] != true || role["ensure"] != "present" {
		t.Errorf("role %v", role)
	}
	if got, _, _ := unstructured.NestedString(role, "passwordSecret", "name"); got != "replica-x1-streaming" {
		t.Errorf("password secret %q", got)
	}
	lines, _, _ := unstructured.NestedStringSlice(cluster.Object, "spec", "postgresql", "pg_hba")
	want := "hostssl replication replica_x1 all scram-sha-256"
	at := hbaIndex(lines, want)
	if at < 0 {
		t.Fatalf("pg_hba %v: the line is missing", lines)
	}
	if again, err := EnsureReplicaStreamingRole(cluster, "replica_x1", "replica-x1-streaming"); err != nil || again {
		t.Errorf("a second call changed the cluster: %v %v", again, err)
	}
	removed, err := RemoveReplicaStreamingRole(cluster, "replica_x1")
	if err != nil || !removed {
		t.Fatalf("removed %v, %v", removed, err)
	}
	lines, _, _ = unstructured.NestedStringSlice(cluster.Object, "spec", "postgresql", "pg_hba")
	if hbaIndex(lines, want) >= 0 {
		t.Error("the replication line stayed")
	}
	roles, _, _ = unstructured.NestedSlice(cluster.Object, "spec", "managed", "roles")
	if len(roles) != 0 {
		t.Errorf("roles %v", roles)
	}
}

func TestEnsureReplicaStreamingRole_AnotherReplicasRoleIsKept(t *testing.T) {
	cluster := sourceCluster(t)
	for _, role := range []string{"replica_a", "replica_b"} {
		if _, err := EnsureReplicaStreamingRole(cluster, role, role+"-pw"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := RemoveReplicaStreamingRole(cluster, "replica_a"); err != nil {
		t.Fatal(err)
	}
	roles, _, _ := unstructured.NestedSlice(cluster.Object, "spec", "managed", "roles")
	if len(roles) != 1 || roles[0].(map[string]interface{})["name"] != "replica_b" {
		t.Errorf("roles %v", roles)
	}
}

func TestEnsureReplicaStreamingRole_RefusesAClusterWithoutOurRules(t *testing.T) {
	cluster := sourceCluster(t)
	unstructured.RemoveNestedField(cluster.Object, "spec", "postgresql", "pg_hba")
	if _, err := EnsureReplicaStreamingRole(cluster, "replica_x1", "pw"); err == nil {
		t.Fatal("a line was added to a cluster whose rules we did not render")
	}
}

func TestBuildReplicaIngressPolicy_AdmitsOnlyTheReplicasNamespaceToTheSourcesDatabasePort(t *testing.T) {
	policy := BuildReplicaIngressPolicy("src-ns", "replica-x1", "src-cluster", "rep-ns")
	if policy.Namespace != "src-ns" || policy.Name != "replica-x1" {
		t.Fatalf("%s/%s", policy.Namespace, policy.Name)
	}
	if got := policy.Spec.PodSelector.MatchLabels[cnpgClusterLabel]; got != "src-cluster" {
		t.Errorf("selects %v", policy.Spec.PodSelector.MatchLabels)
	}
	if len(policy.Spec.Ingress) != 1 || len(policy.Spec.Ingress[0].From) != 1 || len(policy.Spec.Ingress[0].Ports) != 1 {
		t.Fatalf("ingress %+v", policy.Spec.Ingress)
	}
	peer := policy.Spec.Ingress[0].From[0]
	if peer.NamespaceSelector == nil || peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "rep-ns" || peer.PodSelector != nil {
		t.Errorf("peer %+v", peer)
	}
	if port := policy.Spec.Ingress[0].Ports[0]; port.Port.IntValue() != 5432 {
		t.Errorf("port %v", port.Port)
	}
}

func replicaClient(t *testing.T, cluster *unstructured.Unstructured) (*Client, *fake.Clientset) {
	t.Helper()
	clientset := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{CNPGClusterGVR: "ClusterList"}, cluster)
	return NewClientFromInterfaces(clientset, dyn), clientset
}

func streamingSpec() ReplicaStreamingSpec {
	return ReplicaStreamingSpec{SourceNamespace: "org-srcproj01", SourceCluster: domain.NewInfraNames("srcproj01").PostgresCluster(),
		ReplicaNamespace: "org-repl01", ReplicaID: "repl01", Role: "replica_repl01", Password: "pw-value"}
}

func TestEnsureReplicaStreamingAccess_WritesTheSecretTheRoleAndThePolicyAndRemoveUndoesThem(t *testing.T) {
	c, _ := replicaClient(t, sourceCluster(t))
	spec := streamingSpec()
	if err := c.EnsureReplicaStreamingAccess(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	secret, err := c.clientset.CoreV1().Secrets(spec.SourceNamespace).Get(context.Background(), ReplicaStreamingSecretName(spec.ReplicaID), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if secret.Type != corev1.SecretTypeBasicAuth || string(secret.Data["username"]) != spec.Role || string(secret.Data["password"]) != spec.Password {
		t.Errorf("secret type %s", secret.Type)
	}
	cluster, err := c.GetCRD(context.Background(), CNPGClusterGVR, spec.SourceNamespace, spec.SourceCluster)
	if err != nil {
		t.Fatal(err)
	}
	if roles, _, _ := unstructured.NestedSlice(cluster.Object, "spec", "managed", "roles"); len(roles) != 1 {
		t.Errorf("roles %v", roles)
	}
	if _, err := c.clientset.NetworkingV1().NetworkPolicies(spec.SourceNamespace).Get(context.Background(), ReplicaStreamingSecretName(spec.ReplicaID), metav1.GetOptions{}); err != nil {
		t.Errorf("no policy: %v", err)
	}
	if err := c.EnsureReplicaStreamingAccess(context.Background(), spec); err != nil {
		t.Fatalf("a second call: %v", err)
	}
	if err := c.RemoveReplicaStreamingAccess(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if _, err := c.clientset.CoreV1().Secrets(spec.SourceNamespace).Get(context.Background(), ReplicaStreamingSecretName(spec.ReplicaID), metav1.GetOptions{}); err == nil {
		t.Error("the secret stayed")
	}
	cluster, _ = c.GetCRD(context.Background(), CNPGClusterGVR, spec.SourceNamespace, spec.SourceCluster)
	if roles, _, _ := unstructured.NestedSlice(cluster.Object, "spec", "managed", "roles"); len(roles) != 0 {
		t.Errorf("roles %v", roles)
	}
	if _, err := c.clientset.NetworkingV1().NetworkPolicies(spec.SourceNamespace).Get(context.Background(), ReplicaStreamingSecretName(spec.ReplicaID), metav1.GetOptions{}); err == nil {
		t.Error("the policy stayed")
	}
	if err := c.RemoveReplicaStreamingAccess(context.Background(), spec); err != nil {
		t.Fatalf("removing what is gone: %v", err)
	}
}

func hbaIndex(lines []string, want string) int {
	for i, line := range lines {
		if line == want {
			return i
		}
	}
	return -1
}
