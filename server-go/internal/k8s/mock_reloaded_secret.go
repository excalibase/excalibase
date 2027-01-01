package k8s

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// UpdateReloadedSecret is recorded under its own name. A missing Secret is the NotFound a cluster answers.
func (m *MockClient) UpdateReloadedSecret(_ context.Context, namespace, name string, data map[string][]byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "UpdateReloadedSecret:"+namespace+"/"+name)
	if _, ok := m.Secrets[namespace+"/"+name]; !ok {
		return apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, name)
	}
	if m.UpdateSecretError != nil {
		return m.UpdateSecretError
	}
	m.Secrets[namespace+"/"+name] = data
	return nil
}
