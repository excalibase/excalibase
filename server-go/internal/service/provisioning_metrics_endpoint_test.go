package service

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// The metrics endpoint is the primary pod of the stored cluster name, not of the project id.
func TestMetricsEndpointComesFromTheStoredClusterName(t *testing.T) {
	inst := &domain.DatabaseInstance{
		ProjectID: "proj-abc", Namespace: "org-ns",
		Infra: domain.InfraNames{ClusterName: "legacy-cluster", VaultKey: "v", CDCKey: "c", BackupPrefix: "b", SecretPrefix: "s", HostLabel: "h"},
	}
	req := domain.ProvisioningRequest{ProjectName: "proj-abc", DBType: domain.PostgreSQL}

	applyProvisioningResult(inst, req, &provisioner.ProvisioningResult{})

	want := "http://legacy-cluster-postgres-1.org-ns.svc.cluster.local:9187/metrics"
	if inst.MetricsEndpoint != want {
		t.Errorf("MetricsEndpoint = %q, want %q", inst.MetricsEndpoint, want)
	}
}
