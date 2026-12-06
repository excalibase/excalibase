package k8s

import (
	"context"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
)

// UpsertCRD makes the object exist as desired. A new one is created; one that exists is read and replaced under the
// version just read, because the API server refuses a replace that names none. It reads again and retries when
// another writer got there first.
func UpsertCRD(ctx context.Context, client KubeClient, gvr schema.GroupVersionResource, namespace string, desired *unstructured.Unstructured) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		exists, err := client.CRDExists(ctx, gvr, namespace, desired.GetName())
		if err != nil {
			return err
		}
		if !exists {
			return client.ApplyCRD(ctx, gvr, namespace, desired)
		}
		live, err := client.GetCRD(ctx, gvr, namespace, desired.GetName())
		if err != nil {
			return err
		}
		next := desired.DeepCopy()
		next.SetResourceVersion(live.GetResourceVersion())
		return client.UpdateCRD(ctx, gvr, namespace, next)
	})
}
