package k8s

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/util/retry"
)

// What a read replica needs on its source to stream (EXC-956): a login with the REPLICATION attribute, a
// pg_hba line for it, its password in a Secret, and a policy that lets the replica's namespace reach the
// database port. Everything here is named by the replica, so removing one replica leaves the others.

const (
	replicaRolePrefix    = "replica_"
	maxReplicaIDLength   = 40
	replicaStreamingPort = postgresPort
)

const (
	replicationKey     = "replication"
	pgHBAField         = "pg_hba"
	postgresqlField    = "postgresql"
	usernameKey        = "username"
	namespaceNameLabel = "kubernetes.io/metadata.name"
)

// PostgresPort is the port every database listens on, for callers that name it.
const PostgresPort = postgresPort

// pgHBAPath is where a CNPG Cluster lists the pg_hba lines.
var pgHBAPath = []string{"spec", postgresqlField, pgHBAField}

// managedRolesPath is where a CNPG Cluster lists the roles the operator keeps.
var managedRolesPath = []string{"spec", "managed", "roles"}

// clusterHBA reads the cluster's pg_hba lines.
func clusterPgHBA(cluster *unstructured.Unstructured) ([]string, bool, error) {
	return unstructured.NestedStringSlice(cluster.Object, pgHBAPath...)
}

func setClusterHBA(cluster *unstructured.Unstructured, lines []string) error {
	return unstructured.SetNestedStringSlice(cluster.Object, lines, pgHBAPath...)
}

var replicaIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// StreamingRoleName is the replication login one replica uses on its source.
func StreamingRoleName(replicaID string) (string, error) {
	if len(replicaID) > maxReplicaIDLength || !replicaIDPattern.MatchString(replicaID) {
		return "", fmt.Errorf("%q cannot name a replication login", replicaID)
	}
	return replicaRolePrefix + strings.ReplaceAll(replicaID, "-", "_"), nil
}

// ReplicaStreamingSecretName names, in the source's namespace, the Secret and the policy of one replica.
func ReplicaStreamingSecretName(replicaID string) string {
	return "replica-" + replicaID + "-streaming"
}

// ReplicaStreamingSpec says what to set up on a source for one replica.
type ReplicaStreamingSpec struct {
	SourceNamespace  string
	SourceCluster    string
	ReplicaNamespace string
	ReplicaCluster   string
	ReplicaID        string
	Role             string
	Password         string
}

// ErrReplicaSourceHBA refuses a source cluster whose pg_hba the platform did not render.
var ErrReplicaSourceHBA = errors.New("the source cluster has no pg_hba rules of ours to add the replication login to")

// streamingConnectionLimit is how many sessions the replication login may hold: one stream, and a spare for a
// reconnect or a base backup.
const streamingConnectionLimit = int64(3)

const (
	ensureKey     = "ensure"
	ensureAbsent  = "absent"
	ensurePresent = "present"
	hbaRejectAll  = "reject"
	hbaScram      = "scram-sha-256"
	hbaAllKeyword = "all"
)

// EnsureReplicaStreamingRole adds the replication login to the cluster's managed roles, with its pg_hba lines,
// right after the platform's own replication login, and reports whether it changed anything. The login may
// only stream: a second line rejects it for every ordinary connection, which would otherwise fall through to
// the catch-all password line and let it read changes through a logical slot.
func EnsureReplicaStreamingRole(cluster *unstructured.Unstructured, role, passwordSecret string) (bool, error) {
	lines, found, err := clusterPgHBA(cluster)
	if err != nil || !found || len(lines) == 0 {
		return false, errors.Join(ErrReplicaSourceHBA, err)
	}
	roles, _, err := unstructured.NestedSlice(cluster.Object, managedRolesPath...)
	if err != nil {
		return false, err
	}
	changed := false
	if missing := missingStreamingLines(lines, role); len(missing) > 0 {
		changed = true
		if err := setClusterHBA(cluster, insertAfterWatcherLogin(lines, missing...)); err != nil {
			return false, err
		}
	}
	desired := streamingRoleEntry(role, passwordSecret)
	switch at := managedRoleIndex(roles, role); {
	case at < 0:
		roles = append(roles, desired)
	case reflect.DeepEqual(roles[at], desired):
		return changed, nil
	default:
		roles[at] = desired
	}
	return true, unstructured.SetNestedSlice(cluster.Object, roles, managedRolesPath...)
}

func streamingRoleEntry(role, passwordSecret string) map[string]interface{} {
	return map[string]interface{}{
		"name": role, ensureKey: ensurePresent, "login": true, replicationKey: true, "connectionLimit": streamingConnectionLimit,
		"passwordSecret": map[string]interface{}{"name": passwordSecret},
	}
}

// missingStreamingLines are the lines the login needs that the cluster lacks. Lines are matched by their
// fields, so a line the TLS setting rewrote from hostssl to host still counts.
func missingStreamingLines(lines []string, role string) []string {
	var missing []string
	if !slices.ContainsFunc(lines, func(line string) bool { return isStreamingLine(line, role) }) {
		missing = append(missing, streamingHBA(role))
	}
	if !slices.ContainsFunc(lines, func(line string) bool { return isRejectLine(line, role) }) {
		missing = append(missing, rejectHBA(role))
	}
	return missing
}

// hbaFields is a pg_hba line's connection type, database and user when it is a network line of that shape.
func hbaFields(line string) (fields []string, ok bool) {
	fields = strings.Fields(line)
	return fields, len(fields) >= 5 && (fields[0] == hbaHost || fields[0] == hbaHostSSL)
}

func isStreamingLine(line, role string) bool {
	fields, ok := hbaFields(line)
	return ok && fields[1] == replicationKey && fields[2] == role && fields[len(fields)-1] == hbaScram
}

func isRejectLine(line, role string) bool {
	fields, ok := hbaFields(line)
	return ok && fields[1] == hbaAllKeyword && fields[2] == role && fields[len(fields)-1] == hbaRejectAll
}

// isStreamingAccessLine is any line that grants or fences the login, whatever its connection type.
func isStreamingAccessLine(line, role string) bool {
	fields, ok := hbaFields(line)
	return ok && fields[2] == role && (fields[1] == replicationKey || fields[1] == hbaAllKeyword)
}

// RemoveReplicaStreamingRole takes the login's lines off the cluster and turns its managed role to
// ensure: absent, and reports whether it changed anything. The operator never drops a role that is merely
// removed from the list, so the entry stays, as absent, until the role is gone from the database.
func RemoveReplicaStreamingRole(cluster *unstructured.Unstructured, role string) (bool, error) {
	changed := false
	lines, _, err := clusterPgHBA(cluster)
	if err != nil {
		return false, err
	}
	if kept := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return isStreamingAccessLine(line, role) }); len(kept) != len(lines) {
		changed = true
		if err := setClusterHBA(cluster, kept); err != nil {
			return false, err
		}
	}
	roles, _, err := unstructured.NestedSlice(cluster.Object, managedRolesPath...)
	if err != nil {
		return false, err
	}
	absent := map[string]interface{}{"name": role, ensureKey: ensureAbsent}
	switch at := managedRoleIndex(roles, role); {
	case at < 0:
		return changed, nil
	case reflect.DeepEqual(roles[at], absent):
		return changed, nil
	default:
		roles[at] = absent
	}
	return true, unstructured.SetNestedSlice(cluster.Object, roles, managedRolesPath...)
}

// PruneDroppedReplicaRoles drops the ensure: absent entries of replication logins the operator no longer
// reports a password for, which is when the role is gone. The entry of keep is left: it was marked in this very
// pass, and the operator has not seen it yet.
func PruneDroppedReplicaRoles(cluster *unstructured.Unstructured, keep string) (bool, error) {
	roles, _, err := unstructured.NestedSlice(cluster.Object, managedRolesPath...)
	if err != nil {
		return false, err
	}
	reported, _, _ := unstructured.NestedMap(cluster.Object, statusField, "managedRolesStatus", "passwordStatus")
	kept := slices.DeleteFunc(slices.Clone(roles), func(entry interface{}) bool {
		fields, ok := entry.(map[string]interface{})
		name, _ := fields["name"].(string)
		_, stillThere := reported[name]
		return ok && strings.HasPrefix(name, replicaRolePrefix) && name != keep && fields[ensureKey] == ensureAbsent && !stillThere
	})
	if len(kept) == len(roles) {
		return false, nil
	}
	return true, unstructured.SetNestedSlice(cluster.Object, kept, managedRolesPath...)
}

func streamingHBA(role string) string {
	return hbaHostSSL + " " + replicationKey + " " + role + " all " + hbaScram
}

func rejectHBA(role string) string {
	return hbaHost + " " + hbaAllKeyword + " " + role + " all " + hbaRejectAll
}

func managedRoleIndex(roles []interface{}, name string) int {
	return slices.IndexFunc(roles, func(role interface{}) bool {
		entry, ok := role.(map[string]interface{})
		return ok && entry["name"] == name
	})
}

func insertAfterWatcherLogin(lines []string, added ...string) []string {
	at := slices.Index(lines, certLogin("replication", watcherRoleName))
	if at < 0 {
		return append(slices.Clone(lines), added...)
	}
	return slices.Insert(slices.Clone(lines), at+1, added...)
}

// BuildReplicaIngressPolicy lets the replica cluster's pods, and nothing else new, reach the source's database
// pods on the Postgres port. The source namespace's default-deny stays for every other peer.
func BuildReplicaIngressPolicy(sourceNamespace, name, sourceCluster, replicaNamespace, replicaCluster string) *networkingv1.NetworkPolicy {
	port := intstr.FromInt32(replicaStreamingPort)
	tcp := corev1.ProtocolTCP
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: sourceNamespace, Labels: map[string]string{managedByLabel: "excalibase", "excalibase.io/replica-access": "true"}},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{cnpgClusterLabel: sourceCluster}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{namespaceNameLabel: replicaNamespace}},
					PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{cnpgClusterLabel: replicaCluster}},
				}},
				Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &port}},
			}},
		},
	}
}

// EnsureReplicaStreamingAccess sets a source up for one replica: its Secret, its login and line, its policy.
// Calling it again changes nothing.
func (c *Client) EnsureReplicaStreamingAccess(ctx context.Context, spec ReplicaStreamingSpec) error {
	name := ReplicaStreamingSecretName(spec.ReplicaID)
	if err := c.applyStreamingSecret(ctx, spec, name); err != nil {
		return err
	}
	if err := c.changeSourceCluster(ctx, spec, func(cluster *unstructured.Unstructured) (bool, error) {
		changed, err := EnsureReplicaStreamingRole(cluster, spec.Role, name)
		if err != nil {
			return false, err
		}
		pruned, err := PruneDroppedReplicaRoles(cluster, spec.Role)
		return changed || pruned, err
	}); err != nil {
		return err
	}
	return c.applyNetworkPolicy(ctx, BuildReplicaIngressPolicy(spec.SourceNamespace, name, spec.SourceCluster, spec.ReplicaNamespace, spec.ReplicaCluster))
}

// RemoveReplicaStreamingAccess undoes it. What is already gone is not an error.
func (c *Client) RemoveReplicaStreamingAccess(ctx context.Context, spec ReplicaStreamingSpec) error {
	name := ReplicaStreamingSecretName(spec.ReplicaID)
	err := c.clientset.NetworkingV1().NetworkPolicies(spec.SourceNamespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete the replica's network policy: %w", err)
	}
	if err := c.changeSourceCluster(ctx, spec, func(cluster *unstructured.Unstructured) (bool, error) {
		changed, err := RemoveReplicaStreamingRole(cluster, spec.Role)
		if err != nil {
			return false, err
		}
		pruned, err := PruneDroppedReplicaRoles(cluster, spec.Role)
		return changed || pruned, err
	}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return c.DeleteSecret(ctx, spec.SourceNamespace, name)
}

func (c *Client) applyStreamingSecret(ctx context.Context, spec ReplicaStreamingSpec, name string) error {
	secrets := c.clientset.CoreV1().Secrets(spec.SourceNamespace)
	desired := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: spec.SourceNamespace, Labels: map[string]string{"cnpg.io/reload": "true"}},
		Type:       corev1.SecretTypeBasicAuth,
		Data:       map[string][]byte{usernameKey: []byte(spec.Role), replicaPasswordKey: []byte(spec.Password)},
	}
	current, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, desired, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	desired.ResourceVersion = current.ResourceVersion
	_, err = secrets.Update(ctx, desired, metav1.UpdateOptions{})
	return err
}

func (c *Client) changeSourceCluster(ctx context.Context, spec ReplicaStreamingSpec, change func(*unstructured.Unstructured) (bool, error)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cluster, err := c.GetCRD(ctx, CNPGClusterGVR, spec.SourceNamespace, spec.SourceCluster)
		if err != nil {
			return fmt.Errorf("read the source cluster: %w", err)
		}
		fresh := cluster.DeepCopy()
		changed, err := change(fresh)
		if err != nil || !changed {
			return err
		}
		return c.UpdateCRD(ctx, CNPGClusterGVR, spec.SourceNamespace, fresh)
	})
}
