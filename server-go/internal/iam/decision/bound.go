package decision

import (
	"context"
	"database/sql"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// BindContainer says which project container a bound token's project is. Only a route that reads a
// project through its org compares by container; every other project route compares the id as the
// path spells it. A project that does not exist leaves the container empty (the route refuses); a
// read that could not answer is an error, never an empty answer.
func BindContainer(ctx context.Context, dir Directory, caller Caller, row routepolicy.Row, resource Resource) (Caller, error) {
	if caller.BoundProjectID == "" || row.Param != routepolicy.ParamOrg || resource.Kind != KindProject {
		return caller, nil
	}
	container, err := containerHolding(ctx, dir, caller.BoundProjectID)
	if err != nil {
		return caller, err
	}
	caller.BoundContainerID = container
	return caller, nil
}

// containerHolding is the container that holds a project id in any spelling, or "" when there is none.
func containerHolding(ctx context.Context, dir Directory, projectID string) (string, error) {
	var container *domain.Project
	var err error
	if domain.IsContainerID(projectID) {
		container, err = dir.FindProject(ctx, projectID)
	} else {
		key, found, lookupErr := dir.DatabaseKey(ctx, projectID)
		if lookupErr != nil || !found {
			return "", unreadable(lookupErr)
		}
		container, err = dir.ProjectForDatabase(ctx, key)
	}
	if err != nil || container == nil {
		return "", unreadable(err)
	}
	return container.ID, nil
}

// unreadable is err unless it only says nothing is there.
func unreadable(err error) error {
	if err == nil || errors.Is(err, sql.ErrNoRows) || errors.Is(err, storage.ErrContainerNotFound) {
		return nil
	}
	return err
}
