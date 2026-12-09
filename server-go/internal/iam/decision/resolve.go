package decision

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Directory is the part of the store that says which org owns what. Every
// answer is read from the database; nothing the caller sent names an org.
type Directory interface {
	FindOrgByID(ctx context.Context, id string) (*domain.Org, error)
	FindProject(ctx context.Context, id string) (*domain.Project, error)
	// ProjectForDatabase is the container that holds the database with that internal key.
	ProjectForDatabase(ctx context.Context, databaseKey string) (*domain.Project, error)
	// DatabaseKey resolves either spelling of a database id to its internal key.
	DatabaseKey(ctx context.Context, alias string) (key string, found bool, err error)
}

const (
	orgParam      = "orgId"
	projectParam  = "projectId"
	orgName       = "org"
	projectPrefix = "project/"
	databaseKind  = "database"
)

var (
	unresolved  = Resource{Kind: KindUnresolved}
	unavailable = Resource{Kind: KindUnresolved, Unavailable: true}
)

// Resolve finds the resource a matched route is about: the org or project that
// really owns it, and the service inside the project when the row names one.
// bodyOrgID is the org a project-creating request names in its body. An id that
// is not a valid name, or is not found, is KindUnresolved; so is anything that
// would need a guess. A lookup that could not answer is KindUnresolved with
// Unavailable set.
func Resolve(ctx context.Context, dir Directory, match routepolicy.Match, bodyOrgID string) Resource {
	row := match.Row
	switch {
	case row.Param == routepolicy.ParamOrg:
		return resolveOrgRoute(ctx, dir, match)
	case row.Param == routepolicy.ParamProject:
		project := resolveProject(ctx, dir, match.Params[projectParam])
		return within(project, row, match.Params)
	case row.BodyOrgRole != "":
		return resolveOrg(ctx, dir, bodyOrgID)
	}
	return Resource{Kind: KindNone}
}

// resolveOrgRoute is an org route; one that also names a project must name one
// of that org's own.
func resolveOrgRoute(ctx context.Context, dir Directory, match routepolicy.Match) Resource {
	org := resolveOrg(ctx, dir, match.Params[orgParam])
	projectID, namesProject := match.Params[projectParam]
	if org.Kind == KindUnresolved || !namesProject {
		return org
	}
	project := resolveProject(ctx, dir, projectID)
	if project.Kind != KindProject || project.OrgID != org.OrgID {
		return refusal(project)
	}
	return within(project, match.Row, match.Params)
}

func resolveOrg(ctx context.Context, dir Directory, id string) Resource {
	if !isOneSegment(id) {
		return unresolved
	}
	org, err := dir.FindOrgByID(ctx, id)
	if err != nil || org == nil {
		return refusalOf(err)
	}
	return Resource{Kind: KindOrg, OrgID: org.ID, Name: orgName}
}

// resolveProject reads a project container id, or a database id in either
// spelling, and answers for the container that holds it.
func resolveProject(ctx context.Context, dir Directory, id string) Resource {
	if !isOneSegment(id) {
		return unresolved
	}
	var container *domain.Project
	var err error
	databaseKey := ""
	if domain.IsContainerID(id) {
		container, err = dir.FindProject(ctx, id)
	} else if container, databaseKey, err = containerOfDatabase(ctx, dir, id); container == nil && err == nil {
		return unresolved
	}
	if err != nil || container == nil || container.Status == domain.ProjectDeleted || container.DeletedAt != nil {
		return refusalOf(err)
	}
	pathID := container.ID
	if databaseKey != "" {
		pathID = databaseKey
	}
	return Resource{Kind: KindProject, OrgID: container.OrgID, ProjectID: container.ID, PathID: pathID, DatabaseKey: databaseKey,
		Name: projectPrefix + container.ID}
}

func containerOfDatabase(ctx context.Context, dir Directory, alias string) (*domain.Project, string, error) {
	key, found, err := dir.DatabaseKey(ctx, alias)
	if err != nil || !found {
		return nil, "", err
	}
	container, err := dir.ProjectForDatabase(ctx, key)
	return container, key, err
}

// refusalOf is the resource for a failed read: "no such row" is unresolved, and
// anything else is a lookup that could not answer. Neither is ever an allow.
func refusalOf(err error) Resource {
	if err == nil || errors.Is(err, sql.ErrNoRows) || errors.Is(err, storage.ErrContainerNotFound) {
		return unresolved
	}
	return unavailable
}

func refusal(resource Resource) Resource {
	if resource.Unavailable {
		return unavailable
	}
	return unresolved
}

// subResources are the path parameters that name a service inside a project,
// by the service of the row's action.
var subResources = map[string]struct{ kind, param string }{
	"app": {"app", "appId"}, "site": {"site", "siteId"}, "function": {"function", "fnId"}, "storage": {"bucket", "bucket"},
}

// within names the service inside the project the row is about. A row with no
// such id in its path (a list, a create) is about the project; so is a
// database row whose path named the project rather than a database.
func within(project Resource, row routepolicy.Row, params map[string]string) Resource {
	if project.Kind != KindProject {
		return refusal(project)
	}
	kind, id := subResourceOf(row.Action, params, project)
	if id == "" {
		return project
	}
	if !isOneSegment(id) || !iam.ValidResource(project.Name+"/"+kind+"/"+id) {
		return unresolved
	}
	project.Name += "/" + kind + "/" + id
	return project
}

func subResourceOf(action authz.Action, params map[string]string, project Resource) (kind, id string) {
	service := action.Service()
	if service == databaseKind {
		return databaseKind, project.DatabaseKey
	}
	if sub, named := subResources[service]; named {
		return sub.kind, params[sub.param]
	}
	return "", ""
}

// isOneSegment is a name a policy could hold: no slash, within the grammar.
func isOneSegment(id string) bool {
	return id != "" && !strings.Contains(id, "/") && iam.ValidResource(id)
}
