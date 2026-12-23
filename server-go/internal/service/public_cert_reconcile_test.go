package service

import (
	"context"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const certSuffix = "db.example.test"

func certNames(t *testing.T, cluster *unstructured.Unstructured) []string {
	t.Helper()
	names, _, err := unstructured.NestedStringSlice(cluster.Object, "spec", "certificates", "serverAltDNSNames")
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func withPublicDatabaseNames(svc *ProvisioningService, mock *k8s.MockClient) {
	postgres := provisioner.NewPostgreSQLProvisioner(mock, "")
	postgres.SetPublicDomainSuffix(certSuffix)
	svc.factory = provisioner.NewFactory(postgres)
}

// EXC-1097: a project promoted from a replica was never given its public name, so a client that verifies it fails.
func TestReconcilePublicCertNames_GivesAClusterTheNameItLacksOnce(t *testing.T) {
	svc, _, mock := setupClusterChangeTest(t)
	withPublicDatabaseNames(svc, mock)
	host, err := domain.DBEndpointHost(testOpsDB, certSuffix)
	if err != nil {
		t.Fatal(err)
	}
	cluster := opsCluster(t, mock)
	if err := unstructured.SetNestedStringSlice(cluster.Object, []string{"gateway"}, "spec", "certificates", "serverAltDNSNames"); err != nil {
		t.Fatal(err)
	}
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}

	report := svc.ReconcilePublicCertNames(context.Background())
	if report.Updated != 1 || len(report.Failed) != 0 {
		t.Fatalf("report = %+v", report)
	}
	if names := certNames(t, opsCluster(t, mock)); !slices.Equal(names, []string{"gateway", host}) {
		t.Fatalf("names = %v, want the old one kept and %s added", names, host)
	}
	if again := svc.ReconcilePublicCertNames(context.Background()); again.Updated != 0 || len(again.Failed) != 0 {
		t.Fatalf("second pass = %+v, want nothing to do", again)
	}
}

func TestReconcilePublicCertNames_WithoutPublicEndpointsChangesNothing(t *testing.T) {
	svc, _, mock := setupClusterChangeTest(t)
	svc.factory = provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, ""))
	if report := svc.ReconcilePublicCertNames(context.Background()); report.Updated != 0 {
		t.Fatalf("report = %+v", report)
	}
	if names := certNames(t, opsCluster(t, mock)); len(names) != 0 {
		t.Fatalf("names = %v", names)
	}
}

func TestPromoteReplica_GivesTheNewProjectItsPublicName(t *testing.T) {
	p := newPromotable(t)
	withPublicDatabaseNames(p.svc, p.kube)
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	host, err := domain.DBEndpointHost(p.replica.ProjectID, certSuffix)
	if err != nil {
		t.Fatal(err)
	}
	cluster := p.kube.CRDs[p.replica.Namespace+"/"+p.replica.Infra.PostgresCluster()]
	if names := certNames(t, cluster); !slices.Contains(names, host) {
		t.Fatalf("names = %v, want %s", names, host)
	}
}
