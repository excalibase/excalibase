package k8s

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func freeClusterForReadOnly(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	tier, err := config.GetTierConfig(domain.Free)
	if err != nil {
		t.Fatal(err)
	}
	return BuildPostgreSQLCluster(PostgreSQLClusterOpts{ProjectID: "p1", Infra: domain.NewInfraNames("p1"), Namespace: "ns", Tier: tier})
}

func parameterOf(cluster *unstructured.Unstructured, name string) string {
	value, _, _ := unstructured.NestedString(cluster.Object, "spec", "postgresql", "parameters", name)
	return value
}

func TestADiskHoldIsAClusterParameterAndComesOffAgain(t *testing.T) {
	cluster := freeClusterForReadOnly(t)
	since := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	held := WithDiskReadOnly(cluster, DiskReadOnly{Since: since, Uploads: true})

	if got := parameterOf(held, "default_transaction_read_only"); got != "on" {
		t.Fatalf("parameter %q", got)
	}
	state, on := ReadDiskReadOnly(held)
	if !on || !state.Since.Equal(since) || !state.Uploads || state.WritersEnded {
		t.Fatalf("state %+v %v", state, on)
	}
	if _, on := ReadDiskReadOnly(cluster); on {
		t.Fatal("the given cluster was changed")
	}
	lifted := WithoutDiskReadOnly(held)
	if got := parameterOf(lifted, "default_transaction_read_only"); got != "" {
		t.Fatalf("parameter stayed %q", got)
	}
	if _, on := ReadDiskReadOnly(lifted); on {
		t.Fatal("still held")
	}
}

func TestOnlyFreeCapsTemporaryFiles(t *testing.T) {
	free := freeClusterForReadOnly(t)
	if got := parameterOf(free, "temp_file_limit"); got != "512MB" {
		t.Fatalf("free temp_file_limit %q", got)
	}
	standard, _ := config.GetTierConfig(domain.Standard)
	if got := parameterOf(WithTier(free, standard, "50Gi"), "temp_file_limit"); got != "" {
		t.Fatalf("the cap followed the database to a paid plan: %q", got)
	}
}

func TestWithTempFileLimitSaysWhetherItChanged(t *testing.T) {
	free := freeClusterForReadOnly(t)
	if _, changed := WithTempFileLimit(free, "512MB"); changed {
		t.Fatal("the same value was a change")
	}
	without, changed := WithTempFileLimit(free, "")
	if !changed || parameterOf(without, "temp_file_limit") != "" {
		t.Fatal("not removed")
	}
	with, changed := WithTempFileLimit(without, "512MB")
	if !changed || parameterOf(with, "temp_file_limit") != "512MB" {
		t.Fatal("not added")
	}
}
