package handler

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// seedCluster adds the cluster the platform reads its copies and its primary from.
func seedCluster(mock *k8s.MockClient) {
	mock.SetupPostgreSQLMock("test-db", "org1-test-db", 1)
	mock.CRDs["org1-test-db/test-db-postgres"] = &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "test-db-postgres", "namespace": "org1-test-db"},
		"spec":     map[string]any{"instances": int64(1)},
		"status":   map[string]any{"currentPrimary": "test-db-postgres-1"},
	}}
}
