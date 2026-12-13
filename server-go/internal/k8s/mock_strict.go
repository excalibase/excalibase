package k8s

import (
	"fmt"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// strictUpdates is whether the mock holds this kind to the API server's resourceVersion rules.
func (m *MockClient) strictUpdates(gvr schema.GroupVersionResource) bool {
	return m.StrictCRDUpdates && isCustomResource(gvr) || (m.StrictClusterUpdates && gvr == CNPGClusterGVR)
}

// nextResourceVersion is the version the mock's API server gives an object after a write.
func nextResourceVersion(held string) string {
	number, err := strconv.Atoi(held)
	if err != nil {
		return "1"
	}
	return strconv.Itoa(number + 1)
}

// versionedCreateOrReplace is what the API server does with ApplyCRD's create-then-update on a CloudNativePG
// cluster: a new cluster gets version 1, and replacing one that exists needs the version the caller read.
func (m *MockClient) versionedCreateOrReplace(gvr schema.GroupVersionResource, key string, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if _, exists := m.CRDs[key]; exists {
		return m.versionedReplace(gvr, key, obj)
	}
	if obj.GetResourceVersion() != "" {
		return nil, apierrors.NewNotFound(gvr.GroupResource(), obj.GetName())
	}
	stored := obj.DeepCopy()
	stored.SetResourceVersion("1")
	return stored, nil
}

// versionedReplace refuses a replace that names no resourceVersion, or one that is no longer the stored one.
func (m *MockClient) versionedReplace(gvr schema.GroupVersionResource, key string, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if obj.GetResourceVersion() == "" {
		return nil, apierrors.NewInvalid(gvr.GroupVersion().WithKind(obj.GetKind()).GroupKind(), obj.GetName(),
			field.ErrorList{field.Required(field.NewPath(metadataField, "resourceVersion"), "must be specified for an update")})
	}
	held := storedVersion(m.CRDs[key])
	if held != obj.GetResourceVersion() {
		return nil, apierrors.NewConflict(gvr.GroupResource(), obj.GetName(), fmt.Errorf("the object has been modified"))
	}
	stored := obj.DeepCopy()
	stored.SetResourceVersion(nextResourceVersion(held))
	return stored, nil
}

// storedVersion is the version an object carries; one a test placed in the store directly is at version 1.
func storedVersion(obj *unstructured.Unstructured) string {
	if version := obj.GetResourceVersion(); version != "" {
		return version
	}
	return "1"
}

// readAs is what a read of the stored object returns: under strict updates a copy carrying its version, so
// whatever a caller changes and sends back is checked against the stored one.
func (m *MockClient) readAs(gvr schema.GroupVersionResource, obj *unstructured.Unstructured) *unstructured.Unstructured {
	if !m.strictUpdates(gvr) {
		return obj
	}
	read := obj.DeepCopy()
	read.SetResourceVersion(storedVersion(obj))
	return read
}

// builtInGroups are the API groups whose kinds accept an unconditional replace. Every other group, including
// other *.k8s.io ones such as apiextensions, is held to the version rule.
var builtInGroups = groupSet(`apps batch policy autoscaling networking.k8s.io rbac.authorization.k8s.io storage.k8s.io coordination.k8s.io discovery.k8s.io`)

func groupSet(names string) map[string]bool {
	set := map[string]bool{"": true}
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	return set
}

// isCustomResource is whether the API server insists on a resourceVersion for an update of this kind.
func isCustomResource(gvr schema.GroupVersionResource) bool { return !builtInGroups[gvr.Group] }
