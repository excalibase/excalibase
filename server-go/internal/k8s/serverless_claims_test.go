package k8s

import (
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func claimsCluster(serverless bool) *PostgreSQLClusterOpts {
	return &PostgreSQLClusterOpts{
		ProjectID: "abc", Infra: domain.NewInfraNames("abc"), Namespace: "ns", Serverless: serverless,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", CPU: "500m", Memory: "512Mi"},
	}
}

func TestOnlyAServerlessClusterHasOnePodClaims(t *testing.T) {
	if !HasOnePodClaims(BuildPostgreSQLCluster(*claimsCluster(true))) {
		t.Error("a serverless cluster's claims are not ReadWriteOncePod")
	}
	if HasOnePodClaims(BuildPostgreSQLCluster(*claimsCluster(false))) {
		t.Error("an always-on cluster's claims are ReadWriteOncePod")
	}
}

func TestSetServerlessProbesMatchesWhatACreatedServerlessClusterHas(t *testing.T) {
	made := BuildPostgreSQLCluster(*claimsCluster(true))
	patched := BuildPostgreSQLCluster(*claimsCluster(false))
	if err := SetServerlessProbes(patched); err != nil {
		t.Fatal(err)
	}
	want, _, _ := nestedProbes(made)
	got, _, _ := nestedProbes(patched)
	if want == "" || got != want {
		t.Fatalf("patched probes %q, created %q", got, want)
	}
}

func nestedProbes(cluster interface{ UnstructuredContent() map[string]interface{} }) (string, bool, error) {
	probes, found := cluster.UnstructuredContent()["spec"].(map[string]interface{})["probes"]
	return fmtProbes(probes), found, nil
}

func fmtProbes(v interface{}) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
