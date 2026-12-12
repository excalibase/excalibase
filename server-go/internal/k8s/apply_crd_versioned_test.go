package k8s

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

var versionedGVR = schema.GroupVersionResource{Group: "test.io", Version: "v1", Resource: "widgets"}

// refuseVersionedCreate is the API server's rule: a create may not name a resourceVersion.
func refuseVersionedCreate(dyn *dynamicfake.FakeDynamicClient) {
	dyn.PrependReactor("create", "widgets", func(action ktesting.Action) (bool, runtime.Object, error) {
		obj := action.(ktesting.CreateAction).GetObject().(*unstructured.Unstructured)
		if obj.GetResourceVersion() != "" {
			return true, nil, apierrors.NewBadRequest("resourceVersion should not be set on objects to be created")
		}
		return false, nil, nil
	})
}

func widget(version, size string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "test.io/v1",
		"kind":       "Widget",
		"metadata":   map[string]any{"name": "w", "namespace": testNS},
		"spec":       map[string]any{"size": size},
	}}
	if version != "" {
		obj.SetResourceVersion(version)
	}
	return obj
}

// A re-apply that carries the version it read is an update: a create with a
// resourceVersion is refused by the API server, which skipped the update.
func TestApplyCRD_AVersionedObjectIsUpdatedNotCreated(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{versionedGVR: "WidgetList"}, widget("5", "1Gi"))
	refuseVersionedCreate(dyn)
	client := NewClientFromInterfaces(fake.NewSimpleClientset(), dyn)
	ctx := context.Background()

	if err := client.ApplyCRD(ctx, versionedGVR, testNS, widget("5", "2Gi")); err != nil {
		t.Fatalf("re-apply with a resourceVersion: %v", err)
	}
	got, err := client.GetCRD(ctx, versionedGVR, testNS, "w")
	if err != nil {
		t.Fatal(err)
	}
	if size, _, _ := unstructured.NestedString(got.Object, "spec", "size"); size != "2Gi" {
		t.Fatalf("spec not updated: %q", size)
	}
}

// A fresh object still takes the create path.
func TestApplyCRD_AnObjectWithoutAVersionIsCreated(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{versionedGVR: "WidgetList"})
	client := NewClientFromInterfaces(fake.NewSimpleClientset(), dyn)
	if err := client.ApplyCRD(context.Background(), versionedGVR, testNS, widget("", "1Gi")); err != nil {
		t.Fatal(err)
	}
}
