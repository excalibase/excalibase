//go:build live

package service

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// reloadLabel is spelled out: it is the operator's name, and this test must notice when ours differs.
const reloadLabel = "cnpg.io/reload"

// replicaPod is what must stay the same when the operator carries a renewed file into a running replica.
type replicaPod struct {
	uid      string
	restarts int32
	receiver string
}

// replicaFlowKeepsItsAuthority makes the running replica one of those built before EXC-1600 and lets the renewal
// repair it: the lasting certificate has to arrive in the running pod, and the replica has to go on streaming.
func replicaFlowKeepsItsAuthority(t *testing.T, lab *failureLab, source, replica *domain.DatabaseInstance) {
	t.Helper()
	before := lab.makeOlderReplica(t, source, replica)
	name := replicaSecretsOf(replica).ca

	renewer := NewRoleCertificateRenewer(RoleCertificateRenewerConfig{Instances: lab.store, Kube: lab.doc.client})
	if renewed, err := renewer.renewReplicaAuthority(lab.ctx, replica); err != nil || !renewed {
		t.Fatalf("the renewal did not write the replica's copy: renewed %v, %v", renewed, err)
	}
	written := time.Now()
	lasting := strings.TrimSpace(string(lab.secretData(t, replica.Namespace, name)[cnpgCAKey]))
	if labels := lab.secretLabels(t, replica.Namespace, name); labels[reloadLabel] != "true" {
		t.Errorf("the renewed Secret lacks the label %s the operator watches for: %v", reloadLabel, labels)
	}
	lab.awaitReplica(t, "the Secret is renewed, but the operator did not carry it into the running pod", 3*time.Minute, func() (bool, string) {
		file, err := lab.trustedFile(replica)
		return err == nil && file == lasting, fmt.Sprintf("the file Postgres trusts ends on %s, the Secret's on %s, %v", certificateEnd(file), certificateEnd(lasting), err)
	})
	t.Logf("the lasting certificate reached the running pod within %s", time.Since(written).Round(time.Second))
	if end := certificateEnd(lasting); time.Until(end) < 9*365*24*time.Hour {
		t.Errorf("the file in the pod ends on %s, want more than nine years from now", end)
	}
	if after := lab.replicaPodNow(t, replica); after != before {
		t.Errorf("the healthy replica was disturbed: before %+v, after %+v", before, after)
	}

	// The next connection is made with the new file.
	lab.sql(t, source, "SELECT pg_terminate_backend(pid) FROM pg_stat_replication")
	lab.sql(t, source, "CREATE TABLE flow_after_renewal(n int); INSERT INTO flow_after_renewal VALUES (1)")
	lab.awaitReplica(t, "a row written after the stream had to connect again does not arrive", 3*time.Minute, func() (bool, string) {
		out, err := lab.replicaSQL(replica, "SELECT count(*) FROM flow_after_renewal")
		return err == nil && out == "1", fmt.Sprintf("the replica answers %q, %v", out, err)
	})
	now := lab.replicaPodNow(t, replica)
	if now.uid != before.uid || now.restarts != before.restarts {
		t.Errorf("the replica's pod was replaced or restarted: before %+v, after %+v", before, now)
	}
	if now.receiver == before.receiver {
		t.Errorf("the stream was never connected again, so the new file was not tried: receiver %s", now.receiver)
	}
}

// makeOlderReplica leaves the replica as an older server did: the operator's own short certificate in a Secret without
// the reload label, and a pod that was started with it.
func (lab *failureLab) makeOlderReplica(t *testing.T, source, replica *domain.DatabaseInstance) replicaPod {
	t.Helper()
	name := replicaSecretsOf(replica).ca
	short := lab.secretData(t, source.Namespace, source.Infra.PostgresCASecret())[cnpgCAKey]
	if err := lab.doc.client.UpdateSecret(lab.ctx, replica.Namespace, name, map[string][]byte{cnpgCAKey: short}); err != nil {
		t.Fatalf("set-up: put the operator's short certificate into %s: %v", name, err)
	}
	if labels := lab.secretLabels(t, replica.Namespace, name); labels[reloadLabel] != "" {
		t.Fatalf("set-up: %s already carries the label %s, so it is not like an older replica's: %v", name, reloadLabel, labels)
	}
	old := lab.replicaPodNow(t, replica)
	if err := lab.doc.client.DeletePod(lab.ctx, replica.Namespace, replica.Infra.PostgresPrimaryPod()); err != nil {
		t.Fatalf("set-up: start the replica's pod again: %v", err)
	}
	var started replicaPod
	lab.awaitReplica(t, "set-up: no new pod of the replica streams with the short file", 10*time.Minute, func() (bool, string) {
		pod, err := lab.readReplicaPod(replica)
		if err != nil {
			return false, err.Error()
		}
		file, err := lab.trustedFile(replica)
		isShort := file == strings.TrimSpace(string(short))
		started = pod
		return err == nil && pod.uid != old.uid && pod.receiver != "" && isShort,
			fmt.Sprintf("pod is new: %v, receiver: %q, file is the short one: %v, %v", pod.uid != old.uid, pod.receiver, isShort, err)
	})
	return started
}

// awaitReplica waits like eventuallyLive and says what it last saw when the wait ends.
func (lab *failureLab) awaitReplica(t *testing.T, missing string, limit time.Duration, look func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		done, seen := look()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s (waited %s); last seen: %s", missing, limit, seen)
		}
		time.Sleep(3 * time.Second)
	}
}

func (lab *failureLab) secretData(t *testing.T, namespace, name string) map[string][]byte {
	t.Helper()
	data, err := lab.doc.client.GetSecret(lab.ctx, namespace, name)
	if err != nil {
		t.Fatalf("read the Secret %s/%s: %v", namespace, name, err)
	}
	return data
}

func (lab *failureLab) secretLabels(t *testing.T, namespace, name string) map[string]string {
	t.Helper()
	secret, err := lab.doc.client.Clientset().CoreV1().Secrets(namespace).Get(lab.ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the labels of %s/%s: %v", namespace, name, err)
	}
	return secret.Labels
}

func (lab *failureLab) replicaSQL(replica *domain.DatabaseInstance, statement string) (string, error) {
	out, err := lab.doc.client.ExecInPod(lab.ctx, replica.Namespace, replica.Infra.PostgresPrimaryPod(), postgresContainer,
		[]string{"psql", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", replica.DatabaseName, "-tAc", statement})
	return strings.TrimSpace(out), err
}

func (lab *failureLab) replicaPodNow(t *testing.T, replica *domain.DatabaseInstance) replicaPod {
	t.Helper()
	pod, err := lab.readReplicaPod(replica)
	if err != nil {
		t.Fatalf("look at the replica's pod: %v", err)
	}
	return pod
}

// readReplicaPod is the ready pod and the process that receives the stream, empty while it receives nothing.
func (lab *failureLab) readReplicaPod(replica *domain.DatabaseInstance) (replicaPod, error) {
	name := replica.Infra.PostgresPrimaryPod()
	pod, err := lab.doc.client.Clientset().CoreV1().Pods(replica.Namespace).Get(lab.ctx, name, metav1.GetOptions{})
	if err != nil {
		return replicaPod{}, fmt.Errorf("read the pod %s: %w", name, err)
	}
	ready := false
	for _, condition := range pod.Status.Conditions {
		ready = ready || (condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue)
	}
	if !ready || pod.DeletionTimestamp != nil {
		return replicaPod{}, fmt.Errorf("the pod %s is not ready: %s", name, pod.Status.Phase)
	}
	seen := replicaPod{uid: string(pod.UID)}
	for _, container := range pod.Status.ContainerStatuses {
		seen.restarts += container.RestartCount
	}
	seen.receiver, err = lab.replicaSQL(replica, "SELECT pid FROM pg_stat_wal_receiver WHERE status = 'streaming'")
	return seen, err
}

var trustedFilePath = regexp.MustCompile(`sslrootcert='?([^' ]+)`)

// trustedFile reads, in the running pod, the file Postgres names in its connection to the source.
func (lab *failureLab) trustedFile(replica *domain.DatabaseInstance) (string, error) {
	connection, err := lab.replicaSQL(replica, "SHOW primary_conninfo")
	if err != nil {
		return "", fmt.Errorf("ask the replica how it connects: %w", err)
	}
	path := trustedFilePath.FindStringSubmatch(connection)
	if path == nil {
		return "", errors.New("the replica's connection names no sslrootcert")
	}
	content, err := lab.doc.client.ExecInPod(lab.ctx, replica.Namespace, replica.Infra.PostgresPrimaryPod(), postgresContainer, []string{"cat", path[1]})
	if err != nil {
		return "", fmt.Errorf("read %s in the pod: %w", path[1], err)
	}
	return strings.TrimSpace(content), nil
}

// certificateEnd is the zero time for what is no certificate.
func certificateEnd(certificate string) time.Time {
	block, _ := pem.Decode([]byte(certificate))
	if block == nil {
		return time.Time{}
	}
	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}
	}
	return parsed.NotAfter
}
