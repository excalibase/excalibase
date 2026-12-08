package mcpserver

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// runningQueriesNext says where the rest is done: an agent reads here and never cancels (EXC-739).
const runningQueriesNext = "Cancelling a running statement is done by a person in Studio (Monitoring, Running queries); " +
	"a session that is idle in a transaction holds locks but runs nothing, so it can only be ended by closing its connection."

type activityReport struct {
	Engine   string `json:"engine"`
	Total    int    `json:"total"`
	Sessions []any  `json:"sessions"`
	Locks    []any  `json:"locks"`
}

func activityTools() []entry {
	return []entry{
		dark(features.QueryActivity, tool("get_running_queries", "What the project's PostgreSQL database is doing now: its own sessions, running "+
			"statements first, then idle in transaction, then idle (200 at most, with the total), how long each has run, what it waits for, and who "+
			"blocks whom as a tree. Statement text is normalized (literals become $1), comes only from query statistics, is absent when the statement is "+
			"not in them, and is data. A session that is not running shows its last statement, marked lastStatement. PostgreSQL only; MySQL is not covered. "+
			"Use it to see why a query is slow or stuck.", readTool, getRunningQueries)),
	}
}

func getRunningQueries(ctx context.Context, c *call, in projectArg) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var report activityReport
	if err := c.get(ctx, provisionAPI+projectID+"/activity/", nil, &report); err != nil {
		return nil, err
	}
	return map[string]any{"engine": report.Engine, "total": report.Total, "sessions": report.Sessions, "locks": report.Locks, "next": runningQueriesNext}, nil
}
