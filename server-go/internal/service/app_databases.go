package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	readContainerFormat   = "read the container of %s: %w"
	lookUpNamespaceFormat = "look up project namespace: %w"
)

// ErrDatabaseNameAmbiguous refuses a reference to a name two databases of the project share: which one an
// app meant is not guessed.
var ErrDatabaseNameAmbiguous = errors.New("more than one database of the project has that name")

// ContainerDatabaseReader reads which container holds a database and what else that container holds.
type ContainerDatabaseReader interface {
	ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error)
	ServicesOfProject(ctx context.Context, projectID string) ([]domain.ProjectService, error)
}

// AppDatabases answers which databases an app may be given (EXC-946). An app is keyed by its project's
// first database. It may always name that one; with FEATURE_MULTI_DATABASE on, it may also name any other
// database of the same project container. Nothing of another container, or another org, is ever found.
type AppDatabases struct {
	instances  storage.InstanceStore
	containers ContainerDatabaseReader
	flags      features.Flags
}

// NewAppDatabases reads databases from instances and containers; nil flags keep every app to its own database.
func NewAppDatabases(instances storage.InstanceStore, containers ContainerDatabaseReader, flags features.Flags) *AppDatabases {
	return &AppDatabases{instances: instances, containers: containers, flags: flags}
}

func (a *AppDatabases) multi(ctx context.Context) bool {
	return a.containers != nil && features.Enabled(ctx, a.flags, features.MultiDatabase)
}

// Find is the database named name that apps of projectID may use, or nil when there is none.
func (a *AppDatabases) Find(ctx context.Context, projectID, name string) (*domain.DatabaseInstance, error) {
	own, err := a.instances.FindByProjectID(projectID)
	if err != nil || own == nil {
		return nil, err
	}
	ownMatch := own
	if own.DatabaseName == "" || own.DatabaseName != name {
		ownMatch = nil
	}
	if !a.multi(ctx) {
		return ownMatch, nil
	}
	return a.inContainer(ctx, own, ownMatch, name)
}

// inContainer is the one database of own's container named name, own included, so a name the first
// database shares with another is refused rather than answered with the first. A project with no
// container has only its own database.
func (a *AppDatabases) inContainer(ctx context.Context, own, ownMatch *domain.DatabaseInstance, name string) (*domain.DatabaseInstance, error) {
	containerID, err := a.containerOf(ctx, own.ProjectID)
	if err != nil {
		return nil, err
	}
	if containerID == "" {
		return ownMatch, nil
	}
	services, err := a.containers.ServicesOfProject(ctx, containerID)
	if err != nil {
		return nil, fmt.Errorf("list the databases of %s: %w", containerID, err)
	}
	var found *domain.DatabaseInstance
	for _, service := range services {
		if service.Kind != domain.ServiceDatabase {
			continue
		}
		inst, err := a.instances.FindByProjectID(service.ID)
		if err != nil {
			return nil, fmt.Errorf("read database %s: %w", service.ID, err)
		}
		if inst == nil || inst.OrgID != own.OrgID || inst.DatabaseName == "" || inst.DatabaseName != name {
			continue
		}
		if found != nil {
			return nil, ErrDatabaseNameAmbiguous
		}
		found = inst
	}
	return found, nil
}

// ContainerOf is the container whose every database the apps of projectID are fenced to reach, or "" while
// the flag is off or the project has no container: then the fence stays the project's own namespace.
func (a *AppDatabases) ContainerOf(ctx context.Context, projectID string) (string, error) {
	if !a.multi(ctx) {
		return "", nil
	}
	return a.containerOf(ctx, projectID)
}

func (a *AppDatabases) containerOf(ctx context.Context, databaseID string) (string, error) {
	container, err := a.containers.ProjectForDatabase(ctx, databaseID)
	if errors.Is(err, storage.ErrContainerNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf(readContainerFormat, databaseID, err)
	}
	if !domain.IsContainerID(container.ID) {
		return "", nil
	}
	return container.ID, nil
}
