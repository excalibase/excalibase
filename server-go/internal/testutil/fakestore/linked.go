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
}

func (l LinkedInstances) Delete(projectID string) error {
	if err := l.FileSystemStore.Delete(projectID); err != nil {
		return err
	}
	l.Containers.Forget(projectID)
	return nil
}
