package decision

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// BindContainer says which project container a bound token's project is. Only a route that reads a
// project through its org compares by container; every other project route compares the id as the
// path spells it.
func BindContainer(ctx context.Context, dir Directory, caller Caller, row routepolicy.Row, resource Resource) Caller {
	if caller.BoundProjectID == "" || row.Param != routepolicy.ParamOrg || resource.Kind != KindProject {
		return caller
	}
	caller.BoundContainerID = containerHolding(ctx, dir, caller.BoundProjectID)
	return caller
}

// containerHolding is the container that holds a project id in any spelling, or "" when it cannot be read.
func containerHolding(ctx context.Context, dir Directory, projectID string) string {
	var container *domain.Project
	var err error
	if domain.IsContainerID(projectID) {
		container, err = dir.FindProject(ctx, projectID)
	} else if key, found, lookupErr := dir.DatabaseKey(ctx, projectID); found && lookupErr == nil {
		container, err = dir.ProjectForDatabase(ctx, key)
	}
	if err != nil || container == nil {
		return ""
	}
	return container.ID
}
