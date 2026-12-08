package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const backfillsRoute = "/backfills"

type startBackfillArgs struct {
	projectArg
	SQL       string `json:"sql" jsonschema:"one UPDATE statement, UPDATE [schema.]table SET col = value [WHERE ...]; no FROM, JOIN, RETURNING, ORDER BY, LIMIT, alias or second statement, and a SET that reads a column it writes (n = n + 1) is refused"`
	BatchSize int    `json:"batch_size,omitempty" jsonschema:"primary-key values each batch covers; 1000 when left out, at most 100000"`
	PauseMs   int    `json:"pause_ms,omitempty" jsonschema:"milliseconds to wait between batches so live traffic is not starved; 0 when left out, at most 60000"`
}

type backfillArgs struct {
	projectArg
	JobID string `json:"job_id" jsonschema:"the backfill id start_backfill returned"`
}

type listBackfillArgs struct {
	projectArg
	JobID string `json:"job_id,omitempty" jsonschema:"one backfill's progress; leave out to list the project's backfills"`
}

func backfillTools() []entry {
	return []entry{
		dark(features.Backfill, tool("start_backfill", "Run an UPDATE over a big table in primary-key batches instead of one long lock: "+
			"each batch commits on its own, waits for a busy lock instead of failing, and the run can be stopped and continued. "+
			"The table needs a single integer or uuid primary key. The UPDATE should be safe to run again (SET col = value WHERE col IS NULL), because "+
			"after a crash the last batch may run twice. One backfill per table at a time. Poll list_backfills for progress."+confirmDatabaseText, writeTool, startBackfill)),
		dark(features.Backfill, tool("list_backfills", "The project's batched backfills with status, rows done and progress, or one backfill's when job_id is given.", readTool, listBackfills)),
		dark(features.Backfill, tool("stop_backfill", "Ask a backfill to stop after its current batch; what it already committed stays and continue_backfill picks it up.", writeTool, stopBackfill)),
		dark(features.Backfill, tool("continue_backfill", "Run a stopped or failed backfill again from its last committed batch.", writeTool, continueBackfill)),
	}
}

func startBackfill(ctx context.Context, c *call, in startBackfillArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"sql": in.SQL, "batchSize": in.BatchSize, "pauseMs": in.PauseMs}
	var job json.RawMessage
	if err := c.send(ctx, "POST", schemaAPI+projectID+backfillsRoute, nil, body, &job); err != nil {
		return nil, err
	}
	return map[string]any{"backfill": job}, nil
}

func listBackfills(ctx context.Context, c *call, in listBackfillArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	path := schemaAPI + projectID + backfillsRoute
	if in.JobID != "" {
		job, err := segment("job_id", in.JobID)
		if err != nil {
			return nil, err
		}
		path += "/" + job
	}
	var document json.RawMessage
	if err := c.get(ctx, path, nil, &document); err != nil {
		return nil, err
	}
	return map[string]any{"backfills": document}, nil
}

func stopBackfill(ctx context.Context, c *call, in backfillArgs) (any, error) {
	return backfillAction(ctx, c, in, "stop")
}

func continueBackfill(ctx context.Context, c *call, in backfillArgs) (any, error) {
	return backfillAction(ctx, c, in, "continue")
}

func backfillAction(ctx context.Context, c *call, in backfillArgs, action string) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	job, err := segment("job_id", in.JobID)
	if err != nil {
		return nil, err
	}
	var answer json.RawMessage
	if err := c.send(ctx, "POST", schemaAPI+projectID+backfillsRoute+"/"+job+"/"+action, nil, nil, &answer); err != nil {
		return nil, err
	}
	return map[string]any{"backfill": answer}, nil
}
