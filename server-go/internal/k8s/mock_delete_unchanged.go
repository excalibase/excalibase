package k8s

import (
	"context"
	"errors"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// staleWrite is what the API server says of a write over a newer object.
const staleWrite = "the object has been modified"

func (m *MockClient) DeleteCRDUnchanged(_ context.Context, gvr schema.GroupVersionResource, namespace string,
	read *unstructured.Unstructured) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := namespace + "/" + read.GetName()
	m.Calls = append(m.Calls, "DeleteCRD:"+key)
	if m.DeleteCRDError != nil {
		return m.DeleteCRDError
	}
	held, ok := m.CRDs[key]
	if ok && (held.GetUID() != read.GetUID() || m.strictUpdates(gvr) && storedVersion(held) != read.GetResourceVersion()) {
		return apierrors.NewConflict(gvr.GroupResource(), read.GetName(), errors.New(staleWrite))
	}
	delete(m.CRDs, key)
	return nil
}
