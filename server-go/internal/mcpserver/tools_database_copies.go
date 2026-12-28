package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

type databaseCopiesArgs struct {
	projectArg
	Copies               int    `json:"copies" jsonschema:"how many copies of the database run, one per machine: 1, 2 or 3 for Postgres, 1 or 3 for MySQL (MySQL cannot go back down)"`
	AcceptRemovingCopies bool   `json:"accept_removing_copies,omitempty" jsonschema:"set true to allow lowering the number of copies, which removes standby copies and their disks"`
	ConfirmationToken    string `json:"confirmation_token,omitempty" jsonschema:"growing MySQL only: leave out on the first call, which changes nothing and returns what would happen plus a token; ask the user, then pass that token with the same other arguments. Good for five minutes, once"`
}

func databaseCopiesTools() []entry {
	return []entry{
		tool("set_database_copies", "Change how many copies of the project's database run, one per machine, up to what the plan allows. "+
			"More copies give automatic failover and cost more CPU and memory against the plan; each needs a machine of its own. "+
			"Lowering the count removes copies and needs accept_removing_copies. Admins only. Growing a MySQL database cannot be undone and pauses writes, so it asks twice: "+
			"the first call changes nothing and returns a confirmation_token; ask the user before calling again with it.", writeTool, setDatabaseCopies),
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
		// MySQL never goes back down: no consent is asked for what the server refuses.
		engine, err := projectEngine(ctx, c, projectID)
		if err != nil {
			return nil, err
		}
		if engine != engineMySQL {
			return nil, errors.New("this lowers the copies and removes standby copies and their disks; run it again with accept_removing_copies true to go ahead")
		}
	}
	body := map[string]any{"copies": in.Copies}
	if int64(in.Copies) > current.Instances {
		asked, err := confirmMySQLGrowth(ctx, c, projectID, in, body)
		if asked != nil || err != nil {
			return asked, err
		}
	}
	var changed clusterView
	if err := c.send(ctx, http.MethodPut, provisionAPI+projectID+"/copies", nil, body, &changed); err != nil {
		return nil, err
	}
	return changed, nil
}

// mysqlGrowthWarning is what the person is told before growing a MySQL database.
const mysqlGrowthWarning = "Growing a MySQL database pauses writes for about 15 seconds, sometimes longer, when its primary is switched. " +
	"Until the new copies are full, new rows may be on one disk only. If the primary restarts while they fill, writes stop until they are full, which takes longer the more data there is. " +
	"Copies cannot be removed afterwards."

// confirmMySQLGrowth asks twice before a MySQL database grows; the confirmed call accepts the pause.
func confirmMySQLGrowth(ctx context.Context, c *call, projectID string, in databaseCopiesArgs, body map[string]any) (map[string]any, error) {
	engine, err := projectEngine(ctx, c, projectID)
	if err != nil || engine != engineMySQL {
		return nil, err
	}
	if err := c.requireRightToGrow(ctx, projectID); err != nil {
		return nil, err
	}
	target := confirmTarget{project: projectID, id: "copies:" + strconv.Itoa(in.Copies)}
	asked, err := c.confirmTarget(ctx, "set_database_copies", target, in.ConfirmationToken, mysqlGrowthWarning)
	if asked == nil && err == nil {
		body["acceptWritePause"] = true
	}
	return asked, err
}

// requireRightToGrow refuses a caller who may not change the copies before they are asked to confirm, by
// the answer for the action the copies route asks. A caller whose rights cannot be read is refused too.
func (c *call) requireRightToGrow(ctx context.Context, projectID string) error {
	var rights struct {
		CanSetCopies bool `json:"canSetCopies"`
	}
	if err := c.get(ctx, projectsAPI+projectID+"/access/", nil, &rights); err != nil {
		return fmt.Errorf("could not check your rights on this project, so nothing was changed: %w", err)
	}
	if !rights.CanSetCopies {
		return errors.New("insufficient project role: adding copies needs the right to change them (the admin role unless a policy says otherwise) and a token that may write. Nothing was changed")
	}
	return nil
}
