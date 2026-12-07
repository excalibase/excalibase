package fakestore

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// RecordAddFailure mirrors the Postgres writer: an empty reason clears the record.
func (w *fakeWriter) RecordAddFailure(_ context.Context, containerID, reason string) error {
	if !w.live {
		return storage.ErrV2WriteOutsideTransaction
	}
	project, ok := w.projects[containerID]
	if !ok {
		return storage.ErrContainerNotFound
	}
	project.AddFailureReason, project.AddFailureAt = reason, nil
	if reason != "" {
		now := time.Now()
		project.AddFailureAt = &now
	}
	w.projects[containerID] = project
	return nil
}

// Forget drops a database from its container, as deleting its row does in the one Postgres store.
func (p *Projects) Forget(databaseID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.databases, databaseID)
	delete(p.replicas, databaseID)
	delete(p.stubs, databaseID)
	delete(p.namespace, databaseID)
}

// MarkLegacy makes a container read as one made for a legacy database, not by the API.
func (p *Projects) MarkLegacy(containerID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	project := p.projects[containerID]
	project.Native = false
	p.projects[containerID] = project
}
