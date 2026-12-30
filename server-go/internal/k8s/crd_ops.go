package k8s

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// UpdateCRD replaces an existing unstructured CRD resource, keeping the
// optimistic-concurrency check on the object's resourceVersion.
func (c *Client) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	obj = c.noteChange(ctx, gvr, namespace, c.withClusterTolerations(gvr, obj))
	_, err := c.dynamicClient.Resource(gvr).Namespace(namespace).Update(ctx, obj, metav1.UpdateOptions{})
	return err
}

// GetCRD fetches an unstructured CRD resource.
func (c *Client) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	return c.dynamicClient.Resource(gvr).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
}

// DeleteCRD deletes a CRD resource. An already-absent resource is a success
// so a retried teardown is idempotent.
func (c *Client) DeleteCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) error {
	err := c.dynamicClient.Resource(gvr).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// DeleteCRDUnchanged deletes the object with read's identity and version as preconditions.
func (c *Client) DeleteCRDUnchanged(ctx context.Context, gvr schema.GroupVersionResource, namespace string,
	read *unstructured.Unstructured) error {
	uid, version := read.GetUID(), read.GetResourceVersion()
	err := c.dynamicClient.Resource(gvr).Namespace(namespace).Delete(ctx, read.GetName(), metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &version},
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
