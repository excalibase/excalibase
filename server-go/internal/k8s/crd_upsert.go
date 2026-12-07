package k8s

import (
	"context"
	"maps"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
)

// UpsertCRD makes the object exist as desired. A new one is created. One that exists is read and its spec replaced
// under the version just read, and the caller's labels and annotations merged over the live ones: a key the caller
// no longer renders stays. Its finalizers, owner references, status and other metadata stay as they are. It reads again when another writer got there first, including one that
// created the object between the check and the create.
func UpsertCRD(ctx context.Context, client KubeClient, gvr schema.GroupVersionResource, namespace string, desired *unstructured.Unstructured) error {
	return retry.OnError(retry.DefaultRetry, apierrors.IsConflict, func() error {
		exists, err := client.CRDExists(ctx, gvr, namespace, desired.GetName())
		if err != nil {
			return err
		}
		if !exists {
			return createOrRead(ctx, client, gvr, namespace, desired)
		}
		live, err := client.GetCRD(ctx, gvr, namespace, desired.GetName())
		if err != nil {
			return err
		}
		return client.UpdateCRD(ctx, gvr, namespace, mergeDesired(live, desired))
	})
}

// createOrRead creates the object. A refusal that means it exists now (AlreadyExists, or the invalid-for-lack-of-a-
// version an update gives) is a conflict, so the caller reads it again; an Invalid with no object behind it is a
// real refusal of what was rendered, and comes back as it is.
func createOrRead(ctx context.Context, client KubeClient, gvr schema.GroupVersionResource, namespace string, desired *unstructured.Unstructured) error {
	err := client.ApplyCRD(ctx, gvr, namespace, desired)
	if apierrors.IsAlreadyExists(err) || (apierrors.IsInvalid(err) && appearedMeanwhile(ctx, client, gvr, namespace, desired.GetName())) {
		return apierrors.NewConflict(gvr.GroupResource(), desired.GetName(), err)
	}
	return err
}

func appearedMeanwhile(ctx context.Context, client KubeClient, gvr schema.GroupVersionResource, namespace, name string) bool {
	exists, err := client.CRDExists(ctx, gvr, namespace, name)
	return err == nil && exists
}

// mergeDesired is the live object with the caller's spec, and the caller's labels and annotations over its own.
func mergeDesired(live, desired *unstructured.Unstructured) *unstructured.Unstructured {
	next := live.DeepCopy()
	if _, found := desired.Object["spec"]; found {
		next.Object["spec"] = desired.DeepCopy().Object["spec"]
	} else {
		delete(next.Object, "spec")
	}
	next.SetLabels(mergedStrings(live.GetLabels(), desired.GetLabels()))
	next.SetAnnotations(mergedStrings(live.GetAnnotations(), desired.GetAnnotations()))
	return next
}

func mergedStrings(live, desired map[string]string) map[string]string {
	if len(live) == 0 && len(desired) == 0 {
		return nil
	}
	merged := maps.Clone(live)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, desired)
	return merged
}
