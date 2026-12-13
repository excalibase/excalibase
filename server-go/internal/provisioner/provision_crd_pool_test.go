package provisioner

import (
	"context"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	reapplyKey   = "ns/p-postgres"
	poolTokenKey = "excalibase.io/warm-lease-token"
)

// poolAnnotationsGate is a gate that names the annotations the pool keeps.
type poolAnnotationsGate struct{ recordingGate }

func (poolAnnotationsGate) PoolAnnotations() []string {
	return []string{k8s.FencedInstancesAnnotation, hibernationAnnotation, poolTokenKey}
}

func asleepPooledCluster() *unstructured.Unstructured {
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": "p-postgres", "namespace": "ns"},
		"spec":     map[string]interface{}{"instances": int64(1)},
	}}
	cluster.SetAnnotations(map[string]string{
		k8s.FencedInstancesAnnotation: `["*"]`, hibernationAnnotation: hibernationOn, poolTokenKey: "7", "other": "x",
	})
	return cluster
}

func reapply(t *testing.T, mock *k8s.MockClient, gate WarmPoolGate) (*unstructured.Unstructured, error) {
	t.Helper()
	config.PublishPostgresCatalogForTest()
	prov := NewPostgreSQLProvisioner(mock, "")
	if gate != nil {
		prov.SetWarmPoolGate(gate)
	}
	req := domain.ProvisioningRequest{Serverless: true, PostgresVersion: "17"}
	tier := config.TierConfig{Instances: 1, StorageSize: "5Gi", CPU: "0.5", Memory: "512Mi"}
	err := prov.provisionCRD(context.Background(), req, tier, "p", "ns")
	return mock.CRDs[reapplyKey], err
}

// EXC-995: a re-apply of a Cluster the pool manages keeps the fence, the
// hibernation and the lease token, and sends the version it read, which the API
// server requires of a custom resource.
func TestProvisionCRD_AReapplyKeepsThePoolsAnnotations(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.StrictClusterUpdates = true
	mock.CRDs[reapplyKey] = asleepPooledCluster()
	stored, err := reapply(t, mock, &poolAnnotationsGate{recordingGate{manages: true}})
	if err != nil {
		t.Fatal(err)
	}
	annotations := stored.GetAnnotations()
	for key, want := range map[string]string{k8s.FencedInstancesAnnotation: `["*"]`, hibernationAnnotation: hibernationOn, poolTokenKey: "7"} {
		if annotations[key] != want {
			t.Errorf("%s = %q, want %q", key, annotations[key], want)
		}
	}
	if _, kept := annotations["other"]; kept {
		t.Error("an annotation the pool does not own was carried over")
	}
	if size, _, _ := unstructured.NestedString(stored.Object, "spec", "storage", "size"); size != "5Gi" {
		t.Errorf("the spec was not re-applied: storage %q", size)
	}
}

// A Cluster the pool does not manage is re-applied exactly as before.
func TestProvisionCRD_AnUnpooledClusterIsReappliedAsBefore(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.CRDs[reapplyKey] = asleepPooledCluster()
	stored, err := reapply(t, mock, &poolAnnotationsGate{recordingGate{manages: false}})
	if err != nil {
		t.Fatal(err)
	}
	if _, kept := stored.GetAnnotations()[hibernationAnnotation]; kept {
		t.Fatal("an unpooled re-apply carried the hibernation over")
	}
}

// With the flag off there is no gate and the provision path reads nothing more.
func TestProvisionCRD_WithoutThePoolReadsNothingMore(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.CRDs[reapplyKey] = asleepPooledCluster()
	if _, err := reapply(t, mock, nil); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(mock.Calls, func(call string) bool {
		return strings.HasPrefix(call, "GetCRD:") || strings.HasPrefix(call, "CRDExists:")
	}) {
		t.Fatalf("calls %v", mock.Calls)
	}
}

// A first provision with the pool on creates the Cluster as before.
func TestProvisionCRD_AFirstProvisionWithThePoolCreatesTheCluster(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.StrictClusterUpdates = true
	stored, err := reapply(t, mock, &poolAnnotationsGate{recordingGate{manages: true}})
	if err != nil || stored == nil {
		t.Fatalf("stored %v, %v", stored, err)
	}
}
