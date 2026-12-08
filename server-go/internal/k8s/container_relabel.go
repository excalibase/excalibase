package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

var (
	// ErrContainerLabelConflict refuses moving a namespace to another container: the label is set once.
	ErrContainerLabelConflict = errors.New("the namespace already belongs to another project container")
	// ErrNamespaceMissing is a namespace that does not exist.
	ErrNamespaceMissing = errors.New("the namespace does not exist")
	// errNotOrgProjectNamespace refuses labelling anything but a project namespace of the container's org.
	errNotOrgProjectNamespace = errors.New("only a project namespace of the container's organisation takes the container label")
)

const projectNamespaceType = "project"

// containerLabelPatch is the merge patch that adds the container label, conditional on the resourceVersion.
type containerLabelPatch struct {
	Metadata containerLabelPatchMeta `json:"metadata"`
}

type containerLabelPatchMeta struct {
	ResourceVersion string            `json:"resourceVersion"`
	Labels          map[string]string `json:"labels"`
}

func namespaceMissing(name string) error {
	return fmt.Errorf("%w (%s)", ErrNamespaceMissing, name)
}

// LabelContainerNamespace adds the container label to a project namespace made before containers
// existed (EXC-946), so the database namespaces of its container admit its apps. That one label is the
// only change: it is never moved to another container, and a namespace that is not a project namespace
// of orgID is refused. The chart's admission policy holds provisioning to the same rule.
func (c *Client) LabelContainerNamespace(ctx context.Context, name, orgID, containerID string) error {
	if err := validateContainerID(containerID); err != nil {
		return err
	}
	ns, err := c.clientset.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return namespaceMissing(name)
	}
	if err != nil {
		return fmt.Errorf("read namespace %s: %w", name, err)
	}
	if err := checkContainerRelabel(ns.Labels, orgID, containerID); err != nil || ns.Labels[ContainerLabelKey] == containerID {
		return err
	}
	// The resourceVersion makes the patch conditional: a namespace changed meanwhile is read again, not overwritten.
	patch, err := json.Marshal(containerLabelPatch{Metadata: containerLabelPatchMeta{
		ResourceVersion: ns.ResourceVersion,
		Labels:          map[string]string{ContainerLabelKey: containerID},
	}})
	if err != nil {
		return err
	}
	if _, err := c.clientset.CoreV1().Namespaces().Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("label namespace %s with its container: %w", name, err)
	}
	return nil
}

// checkContainerRelabel refuses a namespace that is not orgID's project namespace, or that belongs to another container.
func checkContainerRelabel(labels map[string]string, orgID, containerID string) error {
	if labels["excalibase.io/type"] != projectNamespaceType || orgID == "" || labels["excalibase.io/org"] != orgID {
		return errNotOrgProjectNamespace
	}
	if current, ok := labels[ContainerLabelKey]; ok && current != containerID {
		return ErrContainerLabelConflict
	}
	return nil
}
