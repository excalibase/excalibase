package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// defaultBoundVariable is what an app reads a database through when the caller names no variable.
const (
	defaultBoundVariable = "DATABASE_URL"
	databaseSource       = "database"
	referenceKind        = "reference"
)

// appsNotListed is said of a database that is being restored, or whose apps the caller may not read.
const appsNotListed = "the apps added from this database's page could not be listed: they may read any database of the project"

type databaseView struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	DatabaseName  string   `json:"databaseName"`
	BindName      string   `json:"bindName"`
	DatabaseType  string   `json:"databaseType,omitempty"`
	Status        string   `json:"status"`
	DatabaseState string   `json:"databaseState,omitempty"`
	Apps          []string `json:"apps"`
	AppsNote      string   `json:"appsNote,omitempty"`
}

type appDatabaseBinding struct {
	Variable string `json:"variable"`
	Database string `json:"database"`
}

type bindAppDatabaseArgs struct {
	appArgs
	DatabaseName string   `json:"database_name" jsonschema:"the database to read, as list_project_databases shows it in bindName"`
	Variables    []string `json:"variables,omitempty" jsonschema:"the variables to fill from that database at deploy time; left out takes DATABASE_URL. The credential never passes through MCP"`
}

func projectDatabaseTools() []entry {
	return []entry{
		tool("list_project_databases", "List the databases of a project container, each with its name inside its server (databaseName), the value apps bind it by (bindName), its type, status and the apps that read it. databaseState, when present, is DOWN or UNKNOWN: the database is not seen running whatever status says. "+
			"project_id is the container's id (prj-...), from list_project_containers. Never returns a password. Read-only.", readTool, listProjectDatabases),
		tool("get_app_databases", "Show which databases an app reads, by name: one binding per variable that points at a database. "+
			"Values and secrets are never shown. Read-only.", readTool, getAppDatabases),
		tool("bind_app_database", "Make an app read a database of its project (bindName from list_project_databases). "+
			"The platform refuses a name two databases share and a database of another project. "+
			"Other variables of the app are kept; the change reaches the running app on the next deploy_app.", writeTool, bindAppDatabase),
	}
}

func listProjectDatabases(ctx context.Context, c *call, in projectArg) (any, error) {
	containerID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var services []domain.ProjectService
	if err := c.get(ctx, projectsAPI+containerID+"/services", nil, &services); err != nil {
		return nil, err
	}
	var rows []projectDatabase
	if err := c.get(ctx, provisionAPI, nil, &rows); err != nil {
		return nil, err
	}
	views := databaseViews(services, rows)
	// An app is filed under the database it was added from; one that is being deleted lists none.
	// One that is being restored answers nothing, and says so instead of costing the caller the whole list.
	for i, view := range views {
		if domain.IsNotServable(view.Status) {
			if view.Status == string(domain.StatusRestoring) {
				views[i].AppsNote = appsNotListed
			}
			continue
		}
		err := addAppUsage(ctx, c, view.ID, views)
		var refused *RouteError
		if errors.As(err, &refused) && (refused.Status == http.StatusForbidden || refused.Status == http.StatusNotFound) {
			views[i].AppsNote = appsNotListed
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	return map[string]any{"databases": views}, nil
}

func databaseViews(services []domain.ProjectService, rows []projectDatabase) []databaseView {
	views := []databaseView{}
	for _, service := range services {
		if service.Kind != domain.ServiceDatabase {
			continue
		}
		view := databaseView{ID: service.ID, Name: service.Name, Status: service.Status, DatabaseState: service.DatabaseState, Apps: []string{}}
		for _, row := range rows {
			if row.ProjectID == service.ID {
				view.DatabaseName, view.DatabaseType = row.DatabaseName, row.DatabaseType
			}
		}
		views = append(views, view)
	}
	named := make([]domain.NamedDatabase, len(views))
	for i, view := range views {
		named[i] = domain.NamedDatabase{ID: view.ID, DatabaseName: view.DatabaseName}
	}
	for i := range views {
		// The apps here are the first database's (listProjectDatabases).
		views[i].BindName = domain.DatabaseReferenceName(named, views[i].ID, views[0].ID)
	}
	return views
}

// addAppUsage names, on each database, the apps whose variables reference it.
func addAppUsage(ctx context.Context, c *call, appsProject string, views []databaseView) error {
	var apps []appView
	if err := c.get(ctx, projectsAPI+appsProject+"/apps/", nil, &apps); err != nil {
		return err
	}
	named := make([]domain.NamedDatabase, len(views))
	for i, view := range views {
		named[i] = domain.NamedDatabase{ID: view.ID, DatabaseName: view.DatabaseName}
	}
	for _, app := range apps {
		bindings, err := bindingsOf(ctx, c, appsProject, app.ID)
		if err != nil {
			return err
		}
		for _, binding := range bindings {
			for i := range views {
				if (views[i].ID == binding.Database || domain.DatabaseReferenceName(named, views[i].ID, appsProject) == binding.Database) && !slices.Contains(views[i].Apps, app.Name) {
					views[i].Apps = append(views[i].Apps, app.Name)
				}
			}
		}
	}
	return nil
}

func bindingsOf(ctx context.Context, c *call, projectID, appID string) ([]appDatabaseBinding, error) {
	path, err := appPath(projectID, appID)
	if err != nil {
		return nil, err
	}
	var stored storedApp
	if err := c.get(ctx, path+"/", nil, &stored); err != nil {
		return nil, err
	}
	bindings := []appDatabaseBinding{}
	for _, raw := range stored.Env {
		var variable referenceVariable
		if err := json.Unmarshal(raw, &variable); err != nil {
			return nil, errors.New("the app's stored environment could not be read")
		}
		if variable.Kind == referenceKind && variable.Reference.SourceKind == databaseSource {
			bindings = append(bindings, appDatabaseBinding{Variable: variable.Name, Database: variable.Reference.SourceName})
		}
	}
	return bindings, nil
}

func getAppDatabases(ctx context.Context, c *call, in appArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	bindings, err := bindingsOf(ctx, c, projectID, in.AppID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"bindings": bindings}, nil
}

func bindAppDatabase(ctx context.Context, c *call, in bindAppDatabaseArgs) (any, error) {
	if strings.TrimSpace(in.DatabaseName) == "" {
		return nil, errors.New("database_name is required: use the bindName list_project_databases shows")
	}
	variables := in.Variables
	if len(variables) == 0 {
		variables = []string{defaultBoundVariable}
	}
	return updateApp(ctx, c, updateAppArgs{appArgs: in.appArgs, DatabaseEnv: variables, databaseName: in.DatabaseName})
}

// namedReferences declares each variable as a reference to the database called name. Whether that name
// is the project's to read is the platform's to decide when the app is stored.
func namedReferences(name string, variables []string) ([]json.RawMessage, error) {
	references := make([]json.RawMessage, 0, len(variables))
	for _, variable := range variables {
		if !slices.Contains(postgresVariables, variable) && !slices.Contains(mysqlVariables, variable) {
			return nil, fmt.Errorf("a database exposes no variable %q; it exposes %s (Postgres) or %s (MySQL)", variable, strings.Join(postgresVariables, ", "), strings.Join(mysqlVariables, ", "))
		}
		reference, err := json.Marshal(referenceVariable{Name: variable, Kind: referenceKind,
			Reference: referenceTarget{SourceKind: databaseSource, SourceName: name, Variable: variable}})
		if err != nil {
			return nil, err
		}
		references = append(references, reference)
	}
	return references, nil
}
