package decision

import (
	"context"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// ResolveProject reads a project container id, or a database id in either spelling, and answers for the
// container that holds it, as a route that names a project does. An id that does not resolve is KindUnresolved,
// and one that could not be read is KindUnresolved with Unavailable set.
func ResolveProject(ctx context.Context, dir Directory, id string) Resource {
	return resolveProject(ctx, dir, id)
}

// containerActions are the actions about the project container itself, whatever id spells it.
var containerActions = actionsOf(containerLevelRows)

// spelledActions are the actions a container id or a database id may each name.
var spelledActions = actionsOf(spelledRows)

func actionsOf(rows map[containerRow]bool) map[authz.Action]bool {
	actions := make(map[authz.Action]bool, len(rows))
	for row := range rows {
		actions[row.action] = true
	}
	return actions
}

// levels is, per action, whether some route decides it on a project id and whether some decides it on the org.
type levels struct{ project, org bool }

var actionLevels = sync.OnceValue(func() map[authz.Action]levels {
	found := map[authz.Action]levels{}
	for _, row := range routepolicy.Table() {
		level := found[row.Action]
		level.project = level.project || row.Param == routepolicy.ParamProject
		level.org = level.org || row.Param == routepolicy.ParamOrg
		found[row.Action] = level
	}
	return found
})

// OrgLevel is whether the action is known to be decided on the org itself, never on a project or a database in
// it. An action no route row names (one a handler checks) is not: it is read as one inside a database.
func OrgLevel(action authz.Action) bool {
	level := actionLevels()[action]
	return level.org && !level.project
}

// ScopedName is the resource name a decision on an action in that project is made against: the project
// container for an action about it, the database inside it for every other, which only an id that pins one
// database can give. ok is false for any other pairing: that is unresolved, never a guess. It is the name the
// route table's rows resolve to, for a check that is made inside a handler instead of at a row.
func ScopedName(project Resource, action authz.Action) (name string, ok bool) {
	switch {
	case action == authz.DatabaseCreate:
		return project.Name, project.DatabaseKey == ""
	case containerActions[action]:
		return project.Name, true
	case project.DatabaseKey == "" && spelledActions[action]:
		return project.Name, true
	case project.DatabaseKey == "" || !iam.ValidResource(project.Name+databaseSegment+project.DatabaseKey):
		return "", false
	}
	return project.Name + databaseSegment + project.DatabaseKey, true
}

// Reaches is whether any grant covers the resource's org and, for something inside a project, that project: the
// membership the decision tests before the policies. A grant on one project is no membership of another.
func Reaches(grants []iam.Grant, resource Resource) bool { return isMember(grants, resource) }

// OrgResource is the org named by its id, as an org route resolves it.
func OrgResource(orgID string) Resource { return Resource{Kind: KindOrg, OrgID: orgID, Name: orgName} }
