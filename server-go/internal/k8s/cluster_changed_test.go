package k8s

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

// EXC-1202: a change the platform makes to a database is noted on it, so the restart it causes is not read
// as the database being down.
func TestUpdatingADatabaseClusterNotesWhenItWasChanged(t *testing.T) {
	cluster := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]any{"name": "pg", "namespace": "ns"},
		"spec":     map[string]any{"instances": int64(1)},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{CNPGClusterGVR: "ClusterList"}, cluster)
	client := &Client{dynamicClient: dyn}
	ctx := context.Background()
	read := func() *unstructured.Unstructured {
		live, err := client.GetCRD(ctx, CNPGClusterGVR, "ns", "pg")
		if err != nil {
			t.Fatal(err)
		}
		return live
	}
	update := func(obj *unstructured.Unstructured) {
		if err := client.UpdateCRD(ctx, CNPGClusterGVR, "ns", obj); err != nil {
			t.Fatal(err)
		}
	}

	labelled := read()
	labelled.SetLabels(map[string]string{"a": "b"})
	update(labelled)
	if !ClusterChangedAt(read()).IsZero() {
		t.Fatal("a label restarts nothing")
	}

	resized := read()
	if err := unstructured.SetNestedField(resized.Object, int64(3), "spec", "instances"); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Second)
	update(resized)
	if at := ClusterChangedAt(read()); at.Before(before) {
		t.Fatalf("changed at %v", at)
	}
	if !ClusterChangedAt(resized).IsZero() {
		t.Fatal("the caller's object was changed")
	}
}
