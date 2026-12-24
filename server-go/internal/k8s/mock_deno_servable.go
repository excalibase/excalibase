package k8s

import "context"

// DenoRuntimeServable answers that no pod can serve while a rollout runs; a test that needs one wraps the mock.
func (m *MockClient) DenoRuntimeServable(_ context.Context, namespace string, _ DenoRuntimeSpec) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "DenoRuntimeServable:"+namespace)
	return false, nil
}
