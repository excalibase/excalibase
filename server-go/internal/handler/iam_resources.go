package handler

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	policyProjectRoot   = "project"
	policyProjectPrefix = policyProjectRoot + "/"
	policyDatabaseKind  = "database"
	// errUnknownResource is the one answer for a project or database that is not there and for one of another
	// org, so a policy write is no way to find out whether an id exists.
	errUnknownResource = "a resource in the policy is not one of this organization's"
	errNameByProject   = "name a project by its prj- id"
	errDenyOfCreateMsg = "database:Create names the project, so a deny of it cannot sit on a database: put it on project/{id}"
	errScopeShape      = "a scope is * or project/{project id}"
)

// ResourceDirectory is the part of the store that says what exists and who owns it.
type ResourceDirectory interface {
	FindProject(ctx context.Context, id string) (*domain.Project, error)
	ProjectForDatabase(ctx context.Context, databaseKey string) (*domain.Project, error)
	DatabaseKey(ctx context.Context, alias string) (key string, found bool, err error)
}

// rememberedDirectory answers each question once for the life of one request, so a document that names the same
// project or database many times costs one lookup each. Not for sharing between requests: an answer is never stale
// for longer than the request, which is the point.
type rememberedDirectory struct {
	next      ResourceDirectory
	projects  map[string]lookup[*domain.Project]
	databases map[string]lookup[*domain.Project]
	keys      map[string]lookup[dbKey]
}

type lookup[T any] struct {
	value T
	err   error
}

type dbKey struct {
	key   string
	found bool
}

func newRememberedDirectory(next ResourceDirectory) *rememberedDirectory {
	return &rememberedDirectory{next: next, projects: map[string]lookup[*domain.Project]{},
		databases: map[string]lookup[*domain.Project]{}, keys: map[string]lookup[dbKey]{}}
}

func (d *rememberedDirectory) FindProject(ctx context.Context, id string) (*domain.Project, error) {
	if seen, ok := d.projects[id]; ok {
		return seen.value, seen.err
	}
	project, err := d.next.FindProject(ctx, id)
	d.projects[id] = lookup[*domain.Project]{project, err}
	return project, err
}

func (d *rememberedDirectory) ProjectForDatabase(ctx context.Context, databaseKey string) (*domain.Project, error) {
	if seen, ok := d.databases[databaseKey]; ok {
		return seen.value, seen.err
	}
	project, err := d.next.ProjectForDatabase(ctx, databaseKey)
	d.databases[databaseKey] = lookup[*domain.Project]{project, err}
	return project, err
}

func (d *rememberedDirectory) DatabaseKey(ctx context.Context, alias string) (string, bool, error) {
	if seen, ok := d.keys[alias]; ok {
		return seen.value.key, seen.value.found, seen.err
	}
	key, found, err := d.next.DatabaseKey(ctx, alias)
	d.keys[alias] = lookup[dbKey]{dbKey{key, found}, err}
	return key, found, err
}

var (
	errUnknownProject  = errors.New(errUnknownResource)
	errProjectByID     = errors.New(errNameByProject)
	errDenyOfCreate    = errors.New(errDenyOfCreateMsg)
	errScopeNotProject = errors.New(errScopeShape)
)

// containerDatabaseActions are the database actions a request makes on the project, not on a database: the
// decision names their resource project/{prj}, so a resource under project/{prj}/database/ never matches them.
var containerDatabaseActions = []authz.Action{authz.DatabaseCreate}

// normaliseDocument is the document with every project and database id in its resources written in the form the
// decision matches: a project by its prj- id, a database by its internal key, whichever id the caller used. A
// project or database that is not the org's own is refused with one answer. The names of apps, sites, functions and
// buckets are not looked up: a policy names them by name, and a name freed by a delete means whatever takes it next.
func normaliseDocument(ctx context.Context, dir ResourceDirectory, orgID string, doc iam.Document) (iam.Document, error) {
	dir = newRememberedDirectory(dir)
	out := iam.Document{Version: doc.Version, Statements: make([]iam.Statement, len(doc.Statements))}
	for i, one := range doc.Statements {
		resources, err := normaliseResources(ctx, dir, orgID, one.Resources)
		if err != nil {
			return iam.Document{}, err
		}
		if one.Effect == iam.Deny && namesContainerDatabaseAction(one.Actions) && anyUnderDatabase(resources) {
			return iam.Document{}, errDenyOfCreate
		}
		out.Statements[i] = iam.Statement{Effect: one.Effect, Actions: one.Actions, Resources: resources}
	}
	return out, nil
}

func normaliseResources(ctx context.Context, dir ResourceDirectory, orgID string, resources []string) ([]string, error) {
	out := make([]string, len(resources))
	for i, name := range resources {
		normal, err := normaliseResource(ctx, dir, orgID, name)
		if err != nil {
			return nil, err
		}
		out[i] = normal
	}
	return out, nil
}

// normaliseResource rewrites one resource pattern; a pattern that names no project passes unchanged.
func normaliseResource(ctx context.Context, dir ResourceDirectory, orgID, name string) (string, error) {
	parts := strings.Split(name, "/")
	if parts[0] != policyProjectRoot || len(parts) < 2 || parts[1] == "*" {
		return name, nil
	}
	if !domain.IsContainerID(parts[1]) {
		return "", errProjectByID
	}
	if err := ownProject(ctx, dir, orgID, parts[1]); err != nil {
		return "", err
	}
	if len(parts) >= 4 && parts[2] == policyDatabaseKind && parts[3] != "*" {
		key, err := ownDatabaseKey(ctx, dir, orgID, parts[1], parts[3])
		if err != nil {
			return "", err
		}
		parts[3] = key
	}
	return strings.Join(parts, "/"), nil
}

// ownProject is nil when the container exists and belongs to the org.
func ownProject(ctx context.Context, dir ResourceDirectory, orgID, projectID string) error {
	project, err := dir.FindProject(ctx, projectID)
	return belongsTo(project, err, orgID, "")
}

// ownDatabaseKey resolves either spelling of a database id to its internal key, which must lie in that project.
func ownDatabaseKey(ctx context.Context, dir ResourceDirectory, orgID, projectID, alias string) (string, error) {
	key, found, err := dir.DatabaseKey(ctx, alias)
	if err != nil {
		return "", err
	}
	if !found {
		return "", errUnknownProject
	}
	holder, err := dir.ProjectForDatabase(ctx, key)
	if err := belongsTo(holder, err, orgID, projectID); err != nil {
		return "", err
	}
	return key, nil
}

// belongsTo turns a lookup into nil or the one refusal; a failed lookup stays a failure.
func belongsTo(project *domain.Project, err error, orgID, projectID string) error {
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, storage.ErrContainerNotFound):
		return errUnknownProject
	case err != nil:
		return err
	case project == nil || project.OrgID != orgID || (projectID != "" && project.ID != projectID),
		project.Status == domain.ProjectDeleted || project.DeletedAt != nil:
		return errUnknownProject
	}
	return nil
}

func namesContainerDatabaseAction(actions []string) bool {
	for _, action := range containerDatabaseActions {
		if iam.NamesAction(actions, action) {
			return true
		}
	}
	return false
}

func anyUnderDatabase(resources []string) bool {
	for _, name := range resources {
		parts := strings.Split(name, "/")
		if len(parts) >= 3 && parts[0] == policyProjectRoot && parts[2] == policyDatabaseKind {
			return true
		}
	}
	return false
}

// normaliseScope is an attachment scope in its canonical form: "*", or a project of the org by its prj- id.
func normaliseScope(ctx context.Context, dir ResourceDirectory, orgID, scope string) (string, error) {
	if scope == iam.ScopeAll {
		return scope, nil
	}
	rest, isProject := strings.CutPrefix(scope, policyProjectPrefix)
	if !isProject || strings.Contains(rest, "/") {
		return "", errScopeNotProject
	}
	return normaliseResource(ctx, dir, orgID, scope)
}
