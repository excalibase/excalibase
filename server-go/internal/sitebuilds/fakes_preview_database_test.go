package sitebuilds

import "context"

func (m *memoryStore) SaveAppPreviewDatabase(_ context.Context, projectID, appID string, read bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	connection := m.appConnections[Target{Kind: KindApp, ProjectID: projectID, ID: appID}]
	if connection == nil {
		return ErrNotConnected
	}
	connection.Previews.DatabaseRead = read
	return nil
}
