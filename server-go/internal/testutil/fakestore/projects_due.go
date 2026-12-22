package fakestore

import (
	"context"
	"sort"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.DueContainerStore = (*Projects)(nil)

// dueAndEmpty says whether a container is native, scheduled for deletion, past its date and holds no database.
func (p *Projects) dueAndEmpty(project domain.Project, now time.Time) bool {
	if !project.Native || project.Status != domain.ProjectPendingDeletion || project.DeletionDueAt == nil || project.DeletionDueAt.After(now) {
		return false
	}
	for _, container := range p.databases {
		if container == project.ID {
			return false
		}
	}
	return true
}

// DueNativeContainers lists the containers the deletion sweep owes a removal.
func (p *Projects) DueNativeContainers(_ context.Context, now time.Time) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ids []string
	for id, project := range p.projects {
		if p.dueAndEmpty(project, now) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// RemoveDueContainer removes one due container, keeping or deleting its backups as the choice says.
func (p *Projects) RemoveDueContainer(ctx context.Context, id string, now time.Time, choice storage.BackupChoice) (bool, error) {
	p.mu.Lock()
	project, ok := p.projects[id]
	due := ok && p.dueAndEmpty(project, now)
	p.mu.Unlock()
	if !due {
		return false, nil
	}
	if err := p.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.DeleteEmptyProject(ctx, id, choice) }); err != nil {
		return false, err
	}
	return true, nil
}
