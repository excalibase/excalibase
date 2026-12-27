package mcpserver

import (
	"context"
	"errors"
	"net/http"
)

type databaseCopiesArgs struct {
	projectArg
	Copies               int  `json:"copies" jsonschema:"how many copies of the database run, one per machine: 1, 2 or 3 for Postgres, 1 or 3 for MySQL (MySQL cannot go back down)"`
	AcceptRemovingCopies bool `json:"accept_removing_copies,omitempty" jsonschema:"set true to allow lowering the number of copies, which removes standby copies and their disks"`
	AcceptWritePause     bool `json:"accept_write_pause,omitempty" jsonschema:"MySQL only: set true to accept that growing pauses writes for about 10 seconds and cannot be undone"`
}

func databaseCopiesTools() []entry {
	return []entry{
		tool("set_database_copies", "Change how many copies of the project's database run, one per machine, up to what the plan allows. "+
			"More copies give automatic failover and cost more CPU and memory against the plan; each needs a machine of its own. "+
			"Lowering the count removes copies and needs accept_removing_copies. Growing a MySQL database needs accept_write_pause. Admins only.", writeTool, setDatabaseCopies),
	}
}

func setDatabaseCopies(ctx context.Context, c *call, in databaseCopiesArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var current clusterView
	if err := c.get(ctx, provisionAPI+projectID+"/cluster", nil, &current); err != nil {
		return nil, err
	}
	// Removing copies loses no primary data, so a plain consent flag is enough here
	// (no two-call token); the server still refuses anyone but an Admin.
	// A count below one is no removal: the server refuses it with the real reason.
	if in.Copies >= 1 && int64(in.Copies) < current.Instances && !in.AcceptRemovingCopies {
		return nil, errors.New("this lowers the copies and removes standby copies and their disks; run it again with accept_removing_copies true to go ahead")
	}
	var changed clusterView
	body := map[string]any{"copies": in.Copies}
	if in.AcceptWritePause {
		body["acceptWritePause"] = true
	}
	if err := c.send(ctx, http.MethodPut, provisionAPI+projectID+"/copies", nil, body, &changed); err != nil {
		return nil, err
	}
	return changed, nil
}
