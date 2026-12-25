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

// ErrDatabaseNameAmbiguous refuses a reference to a name two databases of the project share where which one
// was meant is not certain (EXC-1185): it is not guessed.
var ErrDatabaseNameAmbiguous = errors.New("more than one database of the project has that name")

// ContainerDatabaseReader reads which container holds a database and what else that container holds.
type ContainerDatabaseReader interface {
	ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error)
	ServicesOfProject(ctx context.Context, projectID string) ([]domain.ProjectService, error)
}

// AppDatabases answers which databases an app may be given (EXC-946). An app is keyed by its project's
// first database. It may always name that one; it may also name any other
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
	return a.containers != nil
}

// Find is the database that name refers to for apps of projectID, by its database name or its id, or nil when
// there is none.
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

// inContainer is the database of own's container that name refers to, own included. A project with no
// container has only its own database.
func (a *AppDatabases) inContainer(ctx context.Context, own, ownMatch *domain.DatabaseInstance, name string) (*domain.DatabaseInstance, error) {
	containerID, err := a.containerOf(ctx, own.ProjectID)
	if err != nil {
		return nil, err
	}
	if containerID == "" {
		return ownMatch, nil
	}
	all, err := a.databasesOf(ctx, containerID, own.OrgID)
	if err != nil {
		return nil, err
	}
	return referred(all, own.ProjectID, name)
}

// referred is the database of all, listed oldest first, that name refers to for apps of appsDatabase. A name
// several share means the oldest database to that database's own apps: its apps existed only beside it, and
// no newer database could be referred to while the name was shared. For anyone else it is refused.
func referred(all []*domain.DatabaseInstance, appsDatabase, name string) (*domain.DatabaseInstance, error) {
	var named []*domain.DatabaseInstance
	for _, inst := range all {
		if inst.DatabaseName == "" {
			continue
		}
		if inst.ProjectID == name {
			return inst, nil
		}
		if inst.DatabaseName == name {
			named = append(named, inst)
		}
	}
	switch {
	case len(named) == 0:
		return nil, nil
	case len(named) == 1, named[0] == all[0] && all[0].ProjectID == appsDatabase:
		return named[0], nil
	default:
		return nil, ErrDatabaseNameAmbiguous
	}
}

// OthersOf are the databases besides projectID's own that its apps reach, with the flag on: every other
// database of its container that is built, of the same org, no read replica and not being deleted. A single
// host joins each to the project's network (EXC-946).
func (a *AppDatabases) OthersOf(ctx context.Context, projectID string) ([]*domain.DatabaseInstance, error) {
	if !a.multi(ctx) {
		return nil, nil
	}
	own, err := a.instances.FindByProjectID(projectID)
	if err != nil || own == nil {
		return nil, err
	}
	containerID, err := a.containerOf(ctx, projectID)
	if err != nil || containerID == "" {
		return nil, err
	}
	all, err := a.databasesOf(ctx, containerID, own.OrgID)
	if err != nil {
		return nil, err
	}
	var others []*domain.DatabaseInstance
	for _, inst := range all {
		if inst.ProjectID != own.ProjectID && inst.Namespace != "" && !inst.IsReadReplica() && !domain.IsDeletionStatus(inst.Status) {
			others = append(others, inst)
		}
	}
	return others, nil
}

// databasesOf are the databases of a container that belong to orgID.
func (a *AppDatabases) databasesOf(ctx context.Context, containerID, orgID string) ([]*domain.DatabaseInstance, error) {
	services, err := a.containers.ServicesOfProject(ctx, containerID)
	if err != nil {
		return nil, fmt.Errorf("list the databases of %s: %w", containerID, err)
	}
	var found []*domain.DatabaseInstance
	for _, service := range services {
		if service.Kind != domain.ServiceDatabase {
			continue
		}
		inst, err := a.instances.FindByProjectID(service.ID)
		if err != nil {
			return nil, fmt.Errorf("read database %s: %w", service.ID, err)
		}
		if inst != nil && inst.OrgID == orgID {
			found = append(found, inst)
		}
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
