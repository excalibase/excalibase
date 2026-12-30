package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// ownerPasswordField is where the add route shows the owner password, once.
const ownerPasswordField = "password"

// boundRefusal is why a connection limited to one project cannot act on the org's projects.
func boundRefusal(project string) error {
	return fmt.Errorf("this connection is limited to project %s, so it cannot do this: use a connection that is not limited to a project", project)
}

type addProjectDatabaseArgs struct {
	projectArg
	Name            string `json:"name,omitempty" jsonschema:"a name for the database, e.g. ledger. For the project's first database leave it out (list_project_services shows none, or one with status NO_DATABASE): that one takes the project's name. Required for every later one, and unique in the project"`
	DatabaseType    string `json:"database_type" jsonschema:"POSTGRESQL or MYSQL"`
	PostgresVersion string `json:"postgres_version,omitempty" jsonschema:"the Postgres major version, e.g. 17; required for POSTGRESQL (the platform does not choose one), leave it out for MYSQL"`
	DatabaseName    string `json:"database_name,omitempty" jsonschema:"the name of the database inside the server; left out takes the default; for MySQL lowercase letters and digits only"`
}

// addDatabaseBody is the add route's request, in the route's own field names.
type addDatabaseBody struct {
	ProjectName     string `json:"projectName"`
	DatabaseType    string `json:"databaseType"`
	PostgresVersion string `json:"postgresVersion,omitempty"`
	DatabaseName    string `json:"databaseName,omitempty"`
}

// singleHostGap is said where a database is added: on a single host the databases of one project are not fenced from each other.
const singleHostGap = "On a single host, the databases of one project share one network, so a second database can open a connection to the first and to " +
	"the project's apps (each still needs its own login); Kubernetes fences them from each other."

const addDatabasePollHint = "The database is being built in the background and can take minutes. Call list_project_services with this project_id every few seconds " +
	"until its status is no longer PROVISIONING. Its password is never sent to an AI tool; reset it in Studio to get one."

func projectContainerTools() []entry {
	return []entry{
		tool("list_project_containers", "List the project containers of every org the caller belongs to, with the services each holds. "+
			"Refused on a connection limited to one project: use list_project_services there. Read-only.", readTool, listProjectContainers),
		tool("list_project_services", "List what one project container holds: its databases, apps and sites, each with kind, id, name and status. "+
			"project_id is the container's id (prj-...), from list_project_containers. Read-only.", readTool, listProjectServices),
		tool("add_project_database", "Add a database to a project container. It spends the org's plan budget, so it needs the org's owner or admin role, "+
			"and a connection limited to one project is refused. A project holds more than one database only while the platform allows it. "+
			"Give no name for the first database; from the second on it needs a name of its own (unique in the project, even beside one being deleted). "+
			"For POSTGRESQL give postgres_version, one of "+config.SupportedPostgresMajorsMessage()+" (ask the user which). "+singleHostGap+" "+
			"The answer comes back at once with the database provisioning; "+addDatabasePollHint+
			" If a call gets no answer, read list_project_services before calling again.", writeTool, addProjectDatabase),
	}
}

func listProjectContainers(ctx context.Context, c *call, _ noArgs) (any, error) {
	if c.caller.Project != "" {
		return nil, boundRefusal(c.caller.Project)
	}
	var projects []map[string]any
	if err := c.get(ctx, projectsAPI[:len(projectsAPI)-1], nil, &projects); err != nil {
		return nil, err
	}
	if projects == nil {
		projects = []map[string]any{}
	}
	return map[string]any{"projects": projects}, nil
}

func listProjectServices(ctx context.Context, c *call, in projectArg) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var services []map[string]any
	if err := c.get(ctx, projectsAPI+projectID+"/services", nil, &services); err != nil {
		return nil, err
	}
	if services == nil {
		services = []map[string]any{}
	}
	return map[string]any{"services": services}, nil
}

func addProjectDatabase(ctx context.Context, c *call, in addProjectDatabaseArgs) (any, error) {
	if c.caller.Project != "" {
		return nil, boundRefusal(c.caller.Project)
	}
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if in.DatabaseType == "" {
		return nil, errors.New("database_type is required")
	}
	body := addDatabaseBody{ProjectName: in.Name, DatabaseType: in.DatabaseType, PostgresVersion: in.PostgresVersion, DatabaseName: in.DatabaseName}
	header := http.Header{"Prefer": {"respond-async"}}
	var added map[string]any
	if err := c.do(ctx, request{method: http.MethodPost, path: projectsAPI + projectID + "/databases", body: body, header: header}, &added); err != nil {
		return nil, err
	}
	if added == nil {
		added = map[string]any{}
	}
	// The one-time owner password never reaches a model; the owner resets it in Studio.
	delete(added, ownerPasswordField)
	added["poll"] = addDatabasePollHint
	if c.settings.Edge != nil {
		added["singleHostNote"] = singleHostGap
	}
	return added, nil
}
