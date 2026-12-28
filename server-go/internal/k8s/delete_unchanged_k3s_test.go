//go:build integration

package k8s

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/k3smirror"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"

	"github.com/testcontainers/testcontainers-go/modules/k3s"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
)

// EXC-1395: the API server refuses a delete of a custom resource written since it was read.
func TestK3sDeleteCRDUnchanged(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client := k3sDynamicClient(ctx, t)

	definitions := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	things := schema.GroupVersionResource{Group: "test.example.com", Version: "v1", Resource: "things"}
	definition := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]interface{}{"name": "things.test.example.com"},
		"spec": map[string]interface{}{
			"group": things.Group, "scope": "Namespaced",
			"names": map[string]interface{}{"plural": "things", "kind": "Thing"},
			"versions": []interface{}{map[string]interface{}{"name": "v1", "served": true, "storage": true,
				"schema": map[string]interface{}{"openAPIV3Schema": map[string]interface{}{"type": "object"}}}},
		},
	}}
	if _, err := client.dynamicClient.Resource(definitions).Create(ctx, definition, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	thing := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "test.example.com/v1", "kind": "Thing", "metadata": map[string]interface{}{"name": "a"},
	}}
	// The new kind takes a moment to be served.
	for {
		_, err := client.dynamicClient.Resource(things).Namespace("default").Create(ctx, thing, metav1.CreateOptions{})
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
	}

	read, err := client.GetCRD(ctx, things, "default", "a")
	if err != nil {
		t.Fatal(err)
	}
	written := read.DeepCopy()
	written.SetAnnotations(map[string]string{"written": "since"})
	if err := client.UpdateCRD(ctx, things, "default", written); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteCRDUnchanged(ctx, things, "default", read); !apierrors.IsConflict(err) {
		t.Fatalf("a delete at the earlier version answered %v", err)
	}
	now, err := client.GetCRD(ctx, things, "default", "a")
	if err != nil {
		t.Fatalf("the object is gone: %v", err)
	}
	if err := client.DeleteCRDUnchanged(ctx, things, "default", now); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetCRD(ctx, things, "default", "a"); !apierrors.IsNotFound(err) {
		t.Fatalf("still there: %v", err)
	}
}

// k3sDynamicClient is a client of a k3s of its own, gone with the test.
func k3sDynamicClient(ctx context.Context, t *testing.T) *Client {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, testimages.K3S1316); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*k3s.K3sContainer, error) {
		return k3s.Run(ctx, testimages.K3S1316, k3smirror.Option())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("k3s start: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	kubeconfig, err := container.GetKubeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{}
	if client.dynamicClient, err = dynamic.NewForConfig(config); err != nil {
		t.Fatal(err)
	}
	return client
}
