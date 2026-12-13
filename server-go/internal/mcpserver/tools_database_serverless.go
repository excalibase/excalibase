package mcpserver

import (
	"context"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/features"
)

type databaseServerlessArgs struct {
	projectArg
	Serverless bool `json:"serverless" jsonschema:"true makes the database serverless: it sleeps when idle and wakes on the next connection; false makes it always-on"`
}

func databaseServerlessTools() []entry {
	return []entry{
		dark(features.ServerlessWarmPool, tool("set_database_serverless", "Make the project's database serverless (it sleeps when idle and wakes on the next connection) or always-on. "+
			"The price is the same either way. A sleeping database is woken before it is made always-on. Postgres databases that run one copy only; refused where the platform cannot sleep and wake databases. Admins only.", writeTool, setDatabaseServerless)),
	}
}

func setDatabaseServerless(ctx context.Context, c *call, in databaseServerlessArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var changed clusterView
	if err := c.send(ctx, http.MethodPut, provisionAPI+projectID+"/serverless", nil, map[string]any{"serverless": in.Serverless}, &changed); err != nil {
		return nil, err
	}
	return changed, nil
}
