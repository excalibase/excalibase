package fakestore

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// LinkedContainers is a container store whose admitted databases also become rows of the instance store,
// as they do in the one Postgres store.
type LinkedContainers struct {
	*Projects
	Instances storage.InstanceStore
}

func (l LinkedContainers) WithV2Writer(ctx context.Context, fn func(storage.ProjectWriter) error) error {
	var admitted []*domain.DatabaseInstance
	err := l.Projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return fn(linkedWriter{ProjectWriter: w, admitted: &admitted})
	})
	if err != nil {
		return err
	}
	for _, inst := range admitted {
		if err := l.Instances.Create(inst); err != nil {
			return err
		}
	}
	return nil
}

type linkedWriter struct {
	storage.ProjectWriter
	admitted *[]*domain.DatabaseInstance
}

func (w linkedWriter) InsertContainerDatabase(ctx context.Context, inst *domain.DatabaseInstance, containerID string, more bool) (string, error) {
	id, err := w.ProjectWriter.InsertContainerDatabase(ctx, inst, containerID, more)
	if err == nil && id == inst.ProjectID {
		*w.admitted = append(*w.admitted, inst)
	}
	return id, err
}

// LinkedInstances is the instance store of the same link: a row deleted there is gone from its container.
type LinkedInstances struct {
	*storage.FileSystemStore
	Containers *Projects
	// Mirror, when set and true, makes a container for every new row, as the platform store does.
	Mirror *bool
}

// CreateWithinOrgLimit makes the row and, where Mirror says so, its container.
func (l LinkedInstances) CreateWithinOrgLimit(inst *domain.DatabaseInstance, maxProjects int) error {
	if err := l.FileSystemStore.CreateWithinOrgLimit(inst, maxProjects); err != nil {
		return err
	}
	if l.Mirror == nil || !*l.Mirror {
		return nil
	}
	ctx := context.Background()
	container := &domain.Project{OrgID: inst.OrgID, OwnerID: inst.OwnerID, Name: inst.ProjectName,
		Namespace: inst.Namespace, LegacyID: inst.ProjectID, Status: domain.ProjectActive}
	err := l.Containers.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, container) })
	if err != nil {
		return err
	}
	l.Containers.Hold(inst.ProjectID, container.ID, inst.NoDatabase)
	return nil
}

func (l LinkedInstances) Delete(projectID string) error {
	if err := l.FileSystemStore.Delete(projectID); err != nil {
		return err
	}
	l.Containers.Forget(projectID)
	return nil
}
