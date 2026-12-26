package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Why a serverless database stays awake, in the words a user reads.
const (
	KeepAwakeReplica  = "a read replica"
	KeepAwakeFunction = "a function"
	KeepAwakeApp      = "an app that connects to it"
	// KeepAwakeDeletingApp is an app whose removal has not finished: it counts
	// until it is gone, also when the removal is stuck.
	KeepAwakeDeletingApp = "an app that connects to it and is still being deleted"
)

// appDatabaseVariable is the variable an app conventionally reads its connection from.
const appDatabaseVariable = "DATABASE_URL"

// KeepAwakeRules says why a database must not sleep (EXC-1164): what reaches it
// directly and cannot wake it yet.
type KeepAwakeRules struct {
	instances storage.InstanceStore
	replicas  storage.ReplicaReader
	apps      apphost.Store
	functions edgefn.Store
	databases *AppDatabases
}

// NewKeepAwakeRules returns the rules; databases may be nil where apps reach only their own.
func NewKeepAwakeRules(instances storage.InstanceStore, replicas storage.ReplicaReader, apps apphost.Store, functions edgefn.Store, databases *AppDatabases) (*KeepAwakeRules, error) {
	if instances == nil || replicas == nil || apps == nil || functions == nil {
		return nil, errors.New("keep-awake rules: need the projects, replicas, apps and functions")
	}
	return &KeepAwakeRules{instances: instances, replicas: replicas, apps: apps, functions: functions, databases: databases}, nil
}

// Reason is why the project's database stays awake, or "". A store that cannot
// be read is an error, never "no reason".
func (k *KeepAwakeRules) Reason(ctx context.Context, projectID string) (string, error) {
	inst, err := k.instances.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return "", fmt.Errorf(readProjectFailed, projectID, errors.Join(err, errProjectMissing(inst)))
	}
	if inst.IsReadReplica() {
		return KeepAwakeReplica, nil
	}
	replicas, err := k.replicas.FindReplicasOf(projectID)
	if err != nil {
		return "", fmt.Errorf("list the replicas of %s: %w", projectID, err)
	}
	if len(replicas) > 0 {
		return KeepAwakeReplica, nil
	}
	functions, err := k.functions.List(projectID)
	if err != nil {
		return "", fmt.Errorf("list the functions of %s: %w", projectID, err)
	}
	if len(functions) > 0 {
		return KeepAwakeFunction, nil
	}
	return k.appReason(ctx, inst)
}

func errProjectMissing(inst *domain.DatabaseInstance) error {
	if inst == nil {
		return errors.New("the project is not there")
	}
	return nil
}

// appReason looks at the apps of the database's own project and of every other
// database of its container: an app names a database by its database name.
func (k *KeepAwakeRules) appReason(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	owners := []string{inst.ProjectID}
	if k.databases != nil {
		others, err := k.databases.OthersOf(ctx, inst.ProjectID)
		if err != nil {
			return "", fmt.Errorf("list the databases beside %s: %w", inst.ProjectID, err)
		}
		for _, other := range others {
			owners = append(owners, other.ProjectID)
		}
	}
	found := ""
	for _, owner := range owners {
		reason, err := k.appsReason(inst, owner)
		if err != nil || reason == KeepAwakeApp {
			return reason, err
		}
		if reason != "" {
			found = reason
		}
	}
	return found, nil
}

// appsReason looks at one project's apps; a live app is said before a deleted one.
func (k *KeepAwakeRules) appsReason(inst *domain.DatabaseInstance, owner string) (string, error) {
	apps, err := k.apps.List(owner)
	if err != nil {
		return "", fmt.Errorf("list the apps of %s: %w", owner, err)
	}
	found := ""
	for _, app := range apps {
		if !appUsesDatabase(app, inst, owner == inst.ProjectID) {
			continue
		}
		if app.Status != apphost.StatusDeleting {
			return KeepAwakeApp, nil
		}
		found = KeepAwakeDeletingApp
	}
	return found, nil
}

// appUsesDatabase: a reference that names the database, or, for the project's
// own app, a DATABASE_URL of any kind (a preview's is a secret).
func appUsesDatabase(app *apphost.App, inst *domain.DatabaseInstance, own bool) bool {
	for _, variable := range app.Env {
		reference := variable.Reference
		if reference != nil && reference.SourceKind == apphost.SourceDatabase && reference.SourceName == inst.DatabaseName {
			return true
		}
		if own && variable.Name == appDatabaseVariable {
			return true
		}
	}
	return false
}
