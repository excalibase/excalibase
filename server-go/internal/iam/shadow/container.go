package shadow

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// withBoundContainer says which project container a bound token's project is.
// Only a route that reads a project through its org compares by container; every
// other project route compares the id as the path spells it.
func (s *Shadow) withBoundContainer(ctx context.Context, caller decision.Caller, row routepolicy.Row, resource decision.Resource) decision.Caller {
	if caller.BoundProjectID == "" || row.Param != routepolicy.ParamOrg || resource.Kind != decision.KindProject {
		return caller
	}
	caller.BoundContainerID = s.containerOf(ctx, caller.BoundProjectID)
	return caller
}

// containerOf is the container that holds a project id in any spelling, or "" when it cannot be read.
func (s *Shadow) containerOf(ctx context.Context, projectID string) string {
	var container *domain.Project
	var err error
	if domain.IsContainerID(projectID) {
		container, err = s.directory.FindProject(ctx, projectID)
	} else if key, found, lookupErr := s.directory.DatabaseKey(ctx, projectID); found && lookupErr == nil {
		container, err = s.directory.ProjectForDatabase(ctx, key)
	}
	if err != nil || container == nil {
		return ""
	}
	return container.ID
}
