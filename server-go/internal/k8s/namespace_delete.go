package k8s

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const errGetNamespaceFormat = "get namespace %s: %w"

// DeleteNamespace deletes a K8s namespace. An already-absent namespace is a
// success so a retried teardown is idempotent.
func (c *Client) DeleteNamespace(ctx context.Context, name string) error {
	err := c.deleteNamespace(ctx, name)
	if apierrors.IsForbidden(err) {
		return c.settleForbiddenDelete(ctx, name, err)
	}
	return err
}

func (c *Client) deleteNamespace(ctx context.Context, name string) error {
	err := c.clientset.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// settleForbiddenDelete answers a delete the API server refused. Deleting is a grant of the project's own
// RoleBinding, so a namespace that does not exist is refused, not reported missing (EXC-1172): the namespace
// itself, readable cluster-wide, says which it is. A project namespace a cut-off create left without its
// binding is bound and deleted; anything else keeps the refusal.
func (c *Client) settleForbiddenDelete(ctx context.Context, name string, refusal error) error {
	ns, err := c.clientset.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return errors.Join(refusal, fmt.Errorf(errGetNamespaceFormat, name, err))
	case ns.DeletionTimestamp != nil:
		return nil
	case ns.Labels["excalibase.io/type"] != projectNamespaceType || c.projectAccess.validate() != nil:
		return refusal
	}
	if err := c.bindProjectAccess(ctx, name); err != nil {
		return errors.Join(refusal, err)
	}
	return c.deleteNamespace(ctx, name)
}
