package mcpserver

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-943: a project is a container of services (databases, apps, sites). MCP reads containers and what
// they hold. Creating a project and adding a database stay out of MCP (ADR 0037, project lifecycle).

// containersAPI lists the caller's project containers; a container id follows projectsAPI for one of them.
const containersAPI = "/api/projects"

const kindDatabase = "database"

const containersNote = "A container is a project as Studio shows it: a name that holds databases, apps and sites. " +
	"The other tools act on one database: pass that database's id (the id of a service of kind database) as project_id."

type containerService struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Status string `json:"status,omitempty"`
}

// containerSummary is a project container as MCP shows it; where it runs is left out.
type containerSummary struct {
	ID         string             `json:"id"`
	OrgID      string             `json:"orgId,omitempty"`
	Name       string             `json:"name,omitempty"`
	Status     string             `json:"status,omitempty"`
	Services   []containerService `json:"services"`
	AddFailure *containerFailure  `json:"addFailure,omitempty"`
}

// containerFailure is why the container's last add of a database failed.
type containerFailure struct {
	Kind    string `json:"kind,omitempty"`
	Message string `json:"message,omitempty"`
	At      string `json:"at,omitempty"`
}

func containerTools() []entry {
	return []entry{
		dark(features.ProjectContainers, tool("list_services", "What one project holds: its databases, apps and sites, each with its kind, id, name and status. "+
			"project_id is the project's id from list_projects (prj-...) or the id of one of its databases.", readTool, listServices)),
	}
}

func containersOn(ctx context.Context, c *call) bool {
	return features.Enabled(ctx, c.settings.Features, features.ProjectContainers)
}

// visibleContainers reads the caller's containers; a connection limited to one database sees only the
// container that holds it.
func visibleContainers(ctx context.Context, c *call) ([]containerSummary, error) {
	var containers []containerSummary
	if err := c.get(ctx, containersAPI, nil, &containers); err != nil {
		return nil, err
	}
	visible := make([]containerSummary, 0, len(containers))
	for _, container := range containers {
		if c.caller.Project == "" || holdsDatabase(container, c.caller.Project) {
			visible = append(visible, container)
		}
	}
	return visible, nil
}

func holdsDatabase(container containerSummary, databaseID string) bool {
	for _, service := range container.Services {
		if service.Kind == kindDatabase && service.ID == databaseID {
			return true
		}
	}
	return false
}

func listServices(ctx context.Context, c *call, in projectArg) (any, error) {
	projectID, err := c.useProjectOrContainer(in.ProjectID)
	if err != nil {
		return nil, err
	}
	services := []containerService{}
	if err := c.get(ctx, projectsAPI+projectID+"/services", nil, &services); err != nil {
		return nil, err
	}
	return map[string]any{"services": services}, nil
}
