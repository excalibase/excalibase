package sitebuilds

import (
	"context"
	"time"
)

// PreviewDeploysWaiting answers every finished app preview build with a deploy, as the real store's join with a building preview would.
func (m *memoryStore) PreviewDeploysWaiting(_ context.Context, finishedBefore time.Time) ([]*Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var found []*Build
	for _, build := range m.builds {
		finished := build.FinishedAt == nil || build.FinishedAt.Before(finishedBefore)
		if build.Kind == KindApp && build.PreviewID != "" && build.Status == StatusSucceeded && build.DeployID != "" && finished {
			copied := *build
			found = append(found, &copied)
		}
	}
	return found, nil
}
