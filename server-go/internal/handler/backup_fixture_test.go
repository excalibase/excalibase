package handler

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// holdsBackup is a cluster API that holds one completed Backup of inst, the id a restore of it may name.
func holdsBackup(t *testing.T, inst *domain.DatabaseInstance, name string) *k8s.MockClient {
	t.Helper()
	mock := k8s.NewMockClient()
	backup := k8s.BuildManualBackup(inst.Infra, inst.Namespace, name)
	if err := unstructured.SetNestedField(backup.Object, inst.Infra.PostgresCluster(), "spec", "cluster", "name"); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(backup.Object, "completed", "status", "phase"); err != nil {
		t.Fatal(err)
	}
	mock.CRDs[inst.Namespace+"/"+name] = backup
	return mock
}
