//go:build live

package k8s

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/util/retry"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-956: one real promotion. A source and a replica are made with the real CloudNativePG operator, the old
// replace is shown to be refused, and the replica is promoted by reading the live cluster and replacing it under
// its version. Needs a k3d cluster with the operator; KUBECONFIG names it.
//
//	go test ./internal/k8s/ -tags=live -run TestLiveReplicaPromotion -v -count=1 -timeout 25m
const (
	promoSourceNS  = "promo-src"
	promoReplicaNS = "promo-rep"
	promoImage     = "ghcr.io/cloudnative-pg/postgresql:17@sha256:9f9286957d1030e0b5964804b557c635603a296d26c6212372f9d416ebb6f168"
)

func promoKubectl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("kubectl", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func promoTry(args ...string) (string, error) {
	out, err := exec.Command("kubectl", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func promoEventually(t *testing.T, what string, within time.Duration, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		time.Sleep(3 * time.Second)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func promoExec(t *testing.T, namespace, pod, sql string) string {
	t.Helper()
	return promoKubectl(t, "-n", namespace, "exec", pod, "-c", "postgres", "--", "psql", "-U", "postgres", "-qAt", "-c", sql)
}

func promoWait(t *testing.T, what string, within time.Duration, ready func() bool) {
	t.Helper()
	promoEventually(t, what, within, ready)
}

func TestLiveReplicaPromotion(t *testing.T) {
	client, err := NewClientWith(ClientOptions{KubeconfigPath: os.Getenv("KUBECONFIG")})
	if err != nil {
		t.Fatal(err)
	}
	tier, _ := config.GetTierConfig(domain.Standard)
	tier.Instances, tier.CPU, tier.Memory, tier.StorageSize = 1, "250m", "512Mi", "1Gi"
	promoStartSource(t, client, tier)
	spec := promoStreamingSpec()
	opts := promoStartReplica(t, client, tier, spec)
	promoShowTheOldReplaceRefused(t, client, opts)
	promoPromote(t, client, opts)
	promoCheckPromoted(t)
}

const (
	promoSourcePod  = "promosrc-postgres-1"
	promoReplicaPod = "promorep-postgres-1"
	promoReplicaKey = "promorep-postgres"
)

func promoStreamingSpec() ReplicaStreamingSpec {
	return ReplicaStreamingSpec{
		SourceNamespace: promoSourceNS, SourceCluster: "promosrc-postgres",
		ReplicaNamespace: promoReplicaNS, ReplicaCluster: promoReplicaKey, ReplicaID: "promorep",
		Role: "replica_promorep", Password: "streaming-pw-0123456789abcdef",
	}
}

// promoInReplica runs a statement on the replica's database and answers its output, or an error.
func promoInReplica(statement string) (string, error) {
	return promoTry("-n", promoReplicaNS, "exec", promoReplicaPod, "-c", "postgres", "--", "psql", "-U", "postgres", "-qAt", "-c", statement)
}

func promoStartSource(t *testing.T, client *Client, tier config.TierConfig) {
	t.Helper()
	for _, namespace := range []string{promoSourceNS, promoReplicaNS} {
		_, _ = promoTry("create", "namespace", namespace)
	}
	source := BuildPostgreSQLCluster(PostgreSQLClusterOpts{
		ProjectID: "promosrc", Infra: domain.NewInfraNames("promosrc"), Namespace: promoSourceNS, Tier: tier,
		StorageClass: "local-path", ImageName: promoImage, DatabaseName: "shop", MasterUsername: "owner1",
	})
	if err := client.ApplyCRD(context.Background(), CNPGClusterGVR, promoSourceNS, source); err != nil {
		t.Fatalf("create the source: %v", err)
	}
	promoWait(t, "the source ready", 8*time.Minute, func() bool {
		out, err := promoTry("-n", promoSourceNS, "get", "cluster", "promosrc-postgres", "-o", "jsonpath={.status.readyInstances}")
		return err == nil && out == "1"
	})
	promoExec(t, promoSourceNS, promoSourcePod, "create table seen(n int); insert into seen values (1)")
}

// promoStartReplica makes the replica stream from the source and waits until it holds the source's row.
func promoStartReplica(t *testing.T, client *Client, tier config.TierConfig, spec ReplicaStreamingSpec) ReadReplicaOpts {
	t.Helper()
	ctx := context.Background()
	if err := client.EnsureReplicaStreamingAccess(ctx, spec); err != nil {
		t.Fatalf("set the source up for the replica: %v", err)
	}
	ca, err := client.GetSecret(ctx, promoSourceNS, "promosrc-postgres-ca")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CreateSecret(ctx, promoReplicaNS, "promorep-postgres-source-ca", map[string][]byte{"ca.crt": ca["ca.crt"]}); err != nil {
		t.Fatal(err)
	}
	if err := client.CreateSecret(ctx, promoReplicaNS, "promorep-postgres-streaming", map[string][]byte{"password": []byte(spec.Password)}); err != nil {
		t.Fatal(err)
	}
	opts := ReadReplicaOpts{
		Cluster: PostgreSQLClusterOpts{
			ProjectID: "promorep", Infra: domain.NewInfraNames("promorep"), Namespace: promoReplicaNS, Tier: tier,
			StorageClass: "local-path", ImageName: promoImage, DatabaseName: "shop", MasterUsername: "owner1",
		},
		SourceProjectID: "promosrc", SourceNamespace: promoSourceNS, SourceInfra: domain.NewInfraNames("promosrc"),
		StreamingUser: spec.Role, PasswordSecret: "promorep-postgres-streaming", CASecret: "promorep-postgres-source-ca",
	}
	replica, err := BuildReadReplicaCluster(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyCRD(ctx, CNPGClusterGVR, promoReplicaNS, replica); err != nil {
		t.Fatalf("create the replica: %v", err)
	}
	promoWait(t, "the replica streaming", 10*time.Minute, func() bool {
		out, err := promoInReplica("select count(*) from seen")
		return err == nil && out == "1"
	})
	if got := promoExec(t, promoReplicaNS, promoReplicaPod, "select pg_is_in_recovery()"); got != "t" {
		t.Fatalf("the replica is not in recovery: %q", got)
	}
	return opts
}

// promoShowTheOldReplaceRefused is what the first version did: replace the cluster with a freshly rendered object,
// naming no version. The API server refuses it, and the replica stays a replica.
func promoShowTheOldReplaceRefused(t *testing.T, client *Client, opts ReadReplicaOpts) {
	t.Helper()
	opts.Promoted = true
	fresh, _ := BuildReadReplicaCluster(opts)
	err := client.ApplyCRD(context.Background(), CNPGClusterGVR, promoReplicaNS, fresh)
	t.Logf("replacing the live cluster without its version: %v", err)
	if err == nil || !strings.Contains(err.Error(), "resourceVersion") {
		t.Errorf("the API server accepted a replace that names no version: %v", err)
	}
	if got := promoExec(t, promoReplicaNS, promoReplicaPod, "select pg_is_in_recovery()"); got != "t" {
		t.Fatalf("the refused replace changed the replica: %q", got)
	}
}

// promoPromote reads the live cluster and replaces it under its version, as the service does.
func promoPromote(t *testing.T, client *Client, opts ReadReplicaOpts) {
	t.Helper()
	ctx := context.Background()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		live, err := client.GetCRD(ctx, CNPGClusterGVR, promoReplicaNS, promoReplicaKey)
		if err != nil {
			return err
		}
		promoted := live.DeepCopy()
		if err := PromoteReplicaCluster(promoted, opts, nil); err != nil {
			return err
		}
		return client.UpdateCRD(ctx, CNPGClusterGVR, promoReplicaNS, promoted)
	})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	promoWait(t, "the promoted database leaving recovery", 5*time.Minute, func() bool {
		out, err := promoInReplica("select pg_is_in_recovery()")
		return err == nil && out == "f"
	})
}

func promoCheckPromoted(t *testing.T) {
	t.Helper()
	promoExec(t, promoReplicaNS, promoReplicaPod, "insert into seen values (2)")
	if got := promoExec(t, promoReplicaNS, promoReplicaPod, "select count(*) from seen"); got != "2" {
		t.Errorf("the promoted database holds %q rows after a write of its own", got)
	}
	if got := promoExec(t, promoSourceNS, promoSourcePod, "select count(*) from seen"); got != "1" {
		t.Errorf("a write on the promoted database reached its source: %q rows", got)
	}
	t.Logf("promoted: out of recovery, takes writes, the source is untouched")
}
