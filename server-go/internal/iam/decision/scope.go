package decision

import (
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

const (
	databaseSegment = "/database/"
	siteKind        = "site"
	projectsRoot    = "/api/projects/{projectId}"
	orgMembersRoot  = "/api/orgs/{orgId}/projects/{projectId}/members/"
)

// containerRow names a route by its pattern and action.
type containerRow struct {
	pattern string
	action  authz.Action
}

// containerLevelRows is the whole list of rows about the project container itself,
// each checked against its handler. Every other row with a project id is
// stored under a database key, and a container (prj-) can hold several
// databases, so it is named under its database, project/{prj}/database/{key}/...,
// and only an id that pins one database can name it. A row nobody listed here
// is one of those, which only fails closed.
//
//	projects/{id}/services, DELETE projects/{id}: ContainerProjectHandler.containerForCaller reads either id to its container
//	projects/{id}/databases: ContainerDatabaseHandler.AddDatabase wants the container id and answers 409 to a database id
//	projects/{id}/access/: ProjectRightsHandler.Get reads the caller's role on the project, not a database's data
//	orgs/{org}/projects/{id}/members/...: OrgHandler checks {id} belongs to {org}; project_members is container-level
var containerLevelRows = map[containerRow]bool{
	{projectsRoot + "/services", authz.ProjectGet}:               true,
	{projectsRoot, authz.ProjectDelete}:                          true,
	{projectsRoot + "/access/", authz.ProjectGetAccess}:          true,
	{projectsRoot + "/databases", authz.DatabaseCreate}:          true,
	{orgMembersRoot, authz.IAMListMembers}:                       true,
	{orgMembersRoot, authz.IAMManageProjectMembers}:              true,
	{orgMembersRoot + "{userId}", authz.IAMManageProjectMembers}: true,
}

// spelledRows are stored under the id the MCP call was made with, a container's or
// a database's, so each id names its own feed.
var spelledRows = map[containerRow]bool{
	{projectsRoot + "/ai-activity/", authz.ProjectListAiActivity}:                  true,
	{projectsRoot + "/ai-activity/tokens/{tokenHash}", authz.ProjectRevokeAiToken}: true,
}

// storedPerDatabase is whether the row acts on one database: every row not on
// the container list.
func storedPerDatabase(row routepolicy.Row) bool {
	return !containerLevelRows[containerRow{row.Pattern, row.Action}]
}

// scopedToRow is the project resource named as the row needs it: under its
// database for a per-database row, which only an id that pins one database can
// give; as the container for adding a database, which only a container id can
// name. pinned is false for any other pairing: that is unresolved, never a guess.
func scopedToRow(project Resource, row routepolicy.Row) (scoped Resource, pinned bool) {
	switch {
	case row.Action == authz.DatabaseCreate:
		return project, project.DatabaseKey == ""
	case !storedPerDatabase(row):
		return project, true
	case project.DatabaseKey == "" && spelledRows[containerRow{row.Pattern, row.Action}]:
		return project, true
	case project.DatabaseKey == "" || !iam.ValidResource(project.Name+databaseSegment+project.DatabaseKey):
		return project, false
	}
	project.Name += databaseSegment + project.DatabaseKey
	return project, true
}
