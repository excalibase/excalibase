package k8s

import "context"

// DeleteJobWithPods removes the mock's Job object.
func (m *MockClient) DeleteJobWithPods(_ context.Context, namespace, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "DeleteJobWithPods:"+namespace+"/"+name)
	delete(m.CRDs, namespace+"/"+name)
	return nil
}
