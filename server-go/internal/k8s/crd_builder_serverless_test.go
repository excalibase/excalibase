package k8s

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func serverlessTestOpts(serverless bool) PostgreSQLClusterOpts {
	return PostgreSQLClusterOpts{
		ProjectID: "p", Infra: domain.NewInfraNames("p"), Namespace: "ns",
		Tier:       config.TierConfig{Instances: 1, StorageSize: "5Gi", CPU: "0.5", Memory: "512Mi"},
		Serverless: serverless,
	}
}

func claimAccessModes(cluster *unstructured.Unstructured) []string {
	modes, _, _ := unstructured.NestedStringSlice(cluster.Object, "spec", "storage", "pvcTemplate", "accessModes")
	return modes
}

// EXC-994: Kubernetes lets two pods on one node share a ReadWriteOnce claim, so a
// new serverless database's claim is ReadWriteOncePod and the scheduler refuses a
// second pod on its disk.
func TestBuildPostgreSQLCluster_ServerlessClaimIsReadWriteOncePod(t *testing.T) {
	cluster := BuildPostgreSQLCluster(serverlessTestOpts(true))
	if modes := claimAccessModes(cluster); !slices.Equal(modes, []string{"ReadWriteOncePod"}) {
		t.Fatalf("access modes %v", modes)
	}
	if size, _, _ := unstructured.NestedString(cluster.Object, "spec", "storage", "size"); size != "5Gi" {
		t.Fatalf("size %q", size)
	}
	if cluster.GetLabels()[ServerlessLabel] != "true" {
		t.Fatalf("labels %v", cluster.GetLabels())
	}
}

// Every other cluster is rendered exactly as before: no claim template, no label.
func TestBuildPostgreSQLCluster_OrdinaryClaimIsUnchanged(t *testing.T) {
	cluster := BuildPostgreSQLCluster(serverlessTestOpts(false))
	if _, found, _ := unstructured.NestedMap(cluster.Object, "spec", "storage", "pvcTemplate"); found {
		t.Fatal("an always-on cluster got a claim template")
	}
	if _, labelled := cluster.GetLabels()[ServerlessLabel]; labelled {
		t.Fatal("an always-on cluster is labelled serverless")
	}
}

// The label hands a database to the warm pool, so a caller's tag cannot set it.
func TestBuildPostgreSQLCluster_ATagCannotMarkADatabaseServerless(t *testing.T) {
	opts := serverlessTestOpts(false)
	opts.Tags = map[string]string{ServerlessLabel: "true", "team": "a"}
	cluster := BuildPostgreSQLCluster(opts)
	if _, labelled := cluster.GetLabels()[ServerlessLabel]; labelled {
		t.Fatal("a tag marked the database serverless")
	}
	if cluster.GetLabels()["team"] != "a" {
		t.Fatalf("labels %v", cluster.GetLabels())
	}
}

// A plan change rebuilds the spec from the live cluster; the claim template stays.
func TestWithTier_KeepsTheServerlessClaimTemplate(t *testing.T) {
	cluster := BuildPostgreSQLCluster(serverlessTestOpts(true))
	changed := WithTier(cluster, config.TierConfig{Instances: 1, StorageSize: "10Gi", CPU: "1", Memory: "1Gi"}, "10Gi")
	if modes := claimAccessModes(changed); !slices.Equal(modes, []string{"ReadWriteOncePod"}) {
		t.Fatalf("access modes %v", modes)
	}
}

// EXC-995: a wake waits for the pod's readiness, which the kubelet checks at the
// readiness period (CNPG's default is 10 s). A serverless Cluster checks every
// second; the startup budget stays an hour.
func TestBuildPostgreSQLCluster_ServerlessProbesEverySecond(t *testing.T) {
	cluster := BuildPostgreSQLCluster(serverlessTestOpts(true))
	for path, want := range map[string]int64{
		"readiness.periodSeconds": 1, "startup.periodSeconds": 1, "startup.failureThreshold": 3600,
	} {
		fields := append([]string{"spec", "probes"}, strings.Split(path, ".")...)
		if got, _, _ := unstructured.NestedInt64(cluster.Object, fields...); got != want {
			t.Errorf("%s = %d, want %d", path, got, want)
		}
	}
	changed := WithTier(cluster, config.TierConfig{Instances: 1, StorageSize: "10Gi", CPU: "1", Memory: "1Gi"}, "10Gi")
	if got, _, _ := unstructured.NestedInt64(changed.Object, "spec", "probes", "readiness", "periodSeconds"); got != 1 {
		t.Errorf("a plan change dropped the fast readiness: %d", got)
	}
}

func TestBuildPostgreSQLCluster_AnAlwaysOnClusterKeepsCNPGsProbes(t *testing.T) {
	if _, found, _ := unstructured.NestedMap(BuildPostgreSQLCluster(serverlessTestOpts(false)).Object, "spec", "probes"); found {
		t.Fatal("an always-on cluster got probes")
	}
}
