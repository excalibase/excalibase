package k8s

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	errGetNamespaceFmt = "get namespace %s: %w"

	// A project namespace younger than this may still be waiting for provisioning's binding.
	newNamespaceGrace = 2 * time.Minute
	// Reads of a namespace that is bound but does not admit the read yet.
	boundRereads = 3
)

// pendingInProject is clusterBytesStillToClaim, told apart when the read is refused (EXC-1198): provisioning
// may list clusters only where it is bound, and a namespace being made or removed is not. Such a namespace
// holds nothing; any other refusal fails the count, since reading it as nothing would give away taken room.
func (c *Client) pendingInProject(ctx context.Context, namespace string, claimed map[string]int64) (int64, error) {
	pending, err := c.clusterBytesStillToClaim(ctx, namespace, claimed)
	for reread := 0; apierrors.IsForbidden(err); reread++ {
		nothing, bound, checkErr := c.refusedNamespace(ctx, namespace)
		switch {
		case checkErr != nil:
			return 0, errors.Join(err, checkErr)
		case nothing:
			return 0, nil
		case !bound || reread == boundRereads:
			return 0, err
		}
		if waitErr := c.waitBeforeReread(ctx); waitErr != nil {
			return 0, errors.Join(err, waitErr)
		}
		pending, err = c.clusterBytesStillToClaim(ctx, namespace, claimed)
	}
	return pending, err
}

// refusedNamespace says whether a namespace that refused the read can hold nothing: it is gone or going, or
// so new that provisioning is not bound in it, so no cluster can have been made there. bound reports a new
// one whose binding exists and may not be in force yet.
func (c *Client) refusedNamespace(ctx context.Context, name string) (nothing, bound bool, err error) {
	ns, err := c.clientset.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf(errGetNamespaceFmt, name, err)
	}
	if ns.DeletionTimestamp != nil {
		return true, false, nil
	}
	if time.Since(ns.CreationTimestamp.Time) >= newNamespaceGrace {
		return false, false, nil
	}
	_, err = c.clientset.RbacV1().RoleBindings(name).Get(ctx, ProjectRoleBindingName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read provisioning's binding in %s: %w", name, err)
	}
	return false, true, nil
}

func (c *Client) waitBeforeReread(ctx context.Context) error {
	poll := c.accessPoll
	if poll == 0 {
		poll = defaultAccessPoll
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(poll):
		return nil
	}
}
