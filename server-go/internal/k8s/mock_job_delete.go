package k8s

import (
	"context"

	corev1 "k8s.io/api/core/v1"
)

// DeleteJobWithPods removes the mock's Job object.
func (m *MockClient) DeleteJobWithPods(_ context.Context, namespace, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "DeleteJobWithPods:"+namespace+"/"+name)
	delete(m.CRDs, namespace+"/"+name)
	return nil
}

// DeletePod removes the pod from the mock's list.
func (m *MockClient) DeletePod(_ context.Context, namespace, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "DeletePod:"+namespace+"/"+name)
	if m.DeletePodError != nil {
		return m.DeletePodError
	}
	left := []corev1.Pod{}
	for _, pod := range m.Pods[namespace] {
		if pod.Name != name {
			left = append(left, pod)
		}
	}
	m.Pods[namespace] = left
	return nil
}
