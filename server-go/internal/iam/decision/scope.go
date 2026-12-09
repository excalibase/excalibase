package decision

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

const (
	databaseSegment = "/database/"
	siteKind        = "site"
	provisionPrefix = "/api/provision/"
)

// containerServices are the services whose rows are about the project
// container itself. Every other service is stored under the id the path
// carries, which is a database key, and a container (prj-) can hold several
// databases: those rows are named under their database,
// project/{prj}/database/{key}/..., and a service nobody has classified yet is
// one of them, which only fails closed.
//
// Stored per database key, from the tables:
//
//	database, backup, monitoring, documentdb: database_instances and its per-key tables (000001, 000008, 000065)
//	function: edge_functions PRIMARY KEY (project_id, id), 000013:14,21
//	storage:  storage_buckets UNIQUE (project_id, name), 000006:42,49
//	auth:     project_auth_settings, project_auth_providers and project_auth_hooks reference database_instances, 000026:8, 000084:11, 000091:6
//	app:      apps PRIMARY KEY (project_id, id), 000040:18,26
//	site:     sites, project_id, 000076:6
//	schema:   served only behind RequireProjectDatabase, which answers 409 to a prj- id
var containerServices = map[string]bool{"project": true, "iam": true, "org": true, "billing": true}

// storedPerDatabase is whether the row acts on one database. Every route under
// /api/provision is keyed by the database, whatever its action's service says.
func storedPerDatabase(row routepolicy.Row) bool {
	return !containerServices[row.Action.Service()] || strings.HasPrefix(row.Pattern, provisionPrefix)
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
	case project.DatabaseKey == "" || !iam.ValidResource(project.Name+databaseSegment+project.DatabaseKey):
		return project, false
	}
	project.Name += databaseSegment + project.DatabaseKey
	return project, true
}
