package k8s

import (
	"context"
	"maps"
)

func (m *MockClient) CreateDatabaseNamespace(ctx context.Context, name, orgID, containerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "CreateDatabaseNamespace:"+name+"/"+containerID)
	if m.NamespaceError != nil {
		return m.NamespaceError
	}
	labels, err := containerNamespaceLabels(orgID, containerID)
	if err != nil {
		return err
	}
	m.Namespaces[name] = true
	m.NamespaceLabels[name] = labels
	return nil
}

func (m *MockClient) CreateContainerNamespace(ctx context.Context, name, orgID, containerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "CreateContainerNamespace:"+name+"/"+containerID)
	if m.NamespaceError != nil {
		return m.NamespaceError
	}
	labels, err := containerNamespaceLabels(orgID, containerID)
	if err != nil {
		return err
	}
	m.Namespaces[name] = true
	m.NamespaceLabels[name] = labels
	return nil
}

func (m *MockClient) LabelContainerNamespace(ctx context.Context, name, orgID, containerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, "LabelContainerNamespace:"+name+"/"+containerID)
	if err := validateContainerID(containerID); err != nil {
		return err
	}
	if !m.Namespaces[name] {
		return namespaceMissing(name)
	}
	if err := checkContainerRelabel(m.NamespaceLabels[name], orgID, containerID); err != nil {
		return err
	}
	relabelled := maps.Clone(m.NamespaceLabels[name])
	relabelled[ContainerLabelKey] = containerID
	m.NamespaceLabels[name] = relabelled
	return nil
}
