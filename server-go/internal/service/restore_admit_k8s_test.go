package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1293 on Kubernetes: opening takes the shut lines out of the cluster and reads that back.
func TestAdmitCustomersTakesTheShutLinesOutOfTheCluster(t *testing.T) {
	adapter, mock := inPlaceAdapter(t, "completed")
	mock.CRDs[srcCluster] = k8s.WithUnmatchedHold(mock.CRDs[srcCluster])
	mock.ExecAnswerStdin = func(string) (string, error) { return "t\n", nil }

	if err := adapter.AdmitCustomers(context.Background(), backedUpSource()); err != nil {
		t.Fatalf("AdmitCustomers: %v", err)
	}
	lines, _, _ := unstructured.NestedStringSlice(mock.CRDs[srcCluster].Object, "spec", "postgresql", "pg_hba")
	for _, shut := range k8s.UnmatchedHoldLines {
		if slices.Contains(lines, shut) {
			t.Errorf("still shut: %v", lines)
		}
	}
}

// One that cannot be read back is reported, so the restore does not pass for open.
func TestAdmitCustomersThatCannotReadTheOpeningBackFails(t *testing.T) {
	adapter, mock := inPlaceAdapter(t, "completed")
	mock.CRDs[srcCluster] = k8s.WithUnmatchedHold(mock.CRDs[srcCluster])
	mock.UpdateCRDError = errors.New("boom")

	err := adapter.AdmitCustomers(context.Background(), backedUpSource())

	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err %v", err)
	}
}
