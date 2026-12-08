package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/excalibase/provisioning-poc/internal/apidiff"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
)

type schemaChangeArgs struct {
	projectArg
	Schema  string           `json:"schema,omitempty" jsonschema:"the database schema; when left out, public on Postgres and the project's database on MySQL"`
	Changes []apidiff.Change `json:"changes" jsonschema:"the schema changes to ask about, each {op, table, column?, newName?, dataType?}; op is drop_table, rename_table (newName), drop_column, rename_column (newName), set_column_type (dataType), set_not_null or drop_default"`
}

func schemaImpactTools() []entry {
	return []entry{
		tool("check_schema_change", "Ask what schema changes would break in the project's GraphQL and REST API before making them. "+
			"Nothing runs: it reads the schema the API is generated from. Each answer lists the GraphQL fields and REST endpoints a change breaks, "+
			"its severity, and a safe sequence (expand, migrate, contract). Finding statement n is change n. "+
			"checked false means the schema could not be read, and nothing is claimed either way.", writableRead, checkSchemaChange),
	}
}

type impactAnswer struct {
	Breaking bool                     `json:"breaking"`
	Checked  bool                     `json:"checked"`
	Advice   []migrationcheck.Finding `json:"advice"`
}

func checkSchemaChange(ctx context.Context, c *call, in schemaChangeArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if len(in.Changes) == 0 {
		return nil, errors.New("changes needs at least one change")
	}
	query := schemaArgs{Schema: in.Schema}.optionalQuery()
	var answer impactAnswer
	body := map[string]any{"changes": in.Changes}
	if err := c.send(ctx, http.MethodPost, schemaAPI+projectID+"/api-impact", query, body, &answer); err != nil {
		return nil, err
	}
	findings := answer.Advice
	if findings == nil {
		findings = []migrationcheck.Finding{}
	}
	out := map[string]any{"breaking": answer.Breaking, "checked": answer.Checked, "findings": findings, "plan": impactPlan(in.Changes, findings)}
	if !answer.Checked {
		out["note"] = "The schema could not be read, so what these changes break was not read: do not take this for safe."
	}
	return out, nil
}

// optionalQuery is the schema parameter, or none when the caller left it out and the route picks the default.
func (a schemaArgs) optionalQuery() url.Values {
	if a.Schema == "" {
		return url.Values{}
	}
	return a.query()
}

// planEntry is one change with how bad its findings are and the safe sequence for that kind of change.
type planEntry struct {
	Change   int    `json:"change"`
	Op       string `json:"op"`
	Table    string `json:"table"`
	Column   string `json:"column,omitempty"`
	Breaking bool   `json:"breaking"`
	Severity string `json:"severity"`
	Expand   string `json:"expand"`
	Migrate  string `json:"migrate"`
	Contract string `json:"contract"`
}

func impactPlan(changes []apidiff.Change, findings []migrationcheck.Finding) []planEntry {
	plan := make([]planEntry, len(changes))
	for index, change := range changes {
		severity, breaking := changeSeverity(findings, index+1)
		steps := safeSequence(change)
		plan[index] = planEntry{Change: index + 1, Op: change.Op, Table: change.Table, Column: change.Column,
			Breaking: breaking, Severity: severity, Expand: steps[0], Migrate: steps[1], Contract: steps[2]}
	}
	return plan
}

var severityRank = map[string]int{"none": 0, migrationcheck.SeverityLock: 2, migrationcheck.SeverityBreaking: 3}

// changeSeverity is the worst severity among the findings of statement n: breaking, lock, note or none.
func changeSeverity(findings []migrationcheck.Finding, statement int) (string, bool) {
	worst := "none"
	for _, finding := range findings {
		if finding.Statement != statement {
			continue
		}
		rank, known := severityRank[finding.Severity]
		if !known {
			rank = 1
		}
		if rank > severityRank[worst] || (rank == 1 && worst == "none") {
			worst = finding.Severity
		}
	}
	return worst, worst == migrationcheck.SeverityBreaking
}

// safeSequence is the expand, migrate and contract steps for a change, in words an agent can follow.
func safeSequence(change apidiff.Change) [3]string {
	column := fmt.Sprintf("%s.%s", change.Table, change.Column)
	switch change.Op {
	case apidiff.ChangeDropColumn:
		return [3]string{"Nothing to add: stop depending on " + column + ".",
			"Deploy every client without the GraphQL field and REST column " + column + ", and wait until nothing reads it.",
			"Drop the column."}
	case apidiff.ChangeRenameColumn:
		return [3]string{"Add " + change.NewName + " beside " + column + " and keep both in step (a trigger or a generated column).",
			"Move every client to the new name, then stop writing the old one.",
			"Drop " + column + " once nothing reads it."}
	case apidiff.ChangeSetColumnType:
		return [3]string{"Add a new column of type " + change.DataType + " beside " + column + ".",
			"Copy the values in batches (start_backfill), keep both in step, and move clients to the new column.",
			"Drop the old column once nothing reads it."}
	case apidiff.ChangeSetNotNull:
		return [3]string{"Make every client send a value for " + column + ", and backfill the existing nulls in batches.",
			"Add CHECK (" + change.Column + " IS NOT NULL) NOT VALID, then VALIDATE CONSTRAINT it, so no long lock is held.",
			"SET NOT NULL, then drop the check."}
	case apidiff.ChangeDropDefault:
		return [3]string{"Make every client send " + column + " itself.",
			"Deploy them and wait until no insert relies on the default.",
			"Drop the default."}
	case apidiff.ChangeRenameTable:
		return [3]string{"Create " + change.NewName + " as a view or a copy of " + change.Table + " that clients can use.",
			"Move every client to " + change.NewName + ".",
			"Drop the old name once nothing reads it."}
	case apidiff.ChangeDropTable:
		return [3]string{"Nothing to add: stop depending on " + change.Table + ".",
			"Deploy every client without its GraphQL fields and REST path, and wait until nothing reads it.",
			"Drop the table."}
	}
	return [3]string{"", "", ""}
}
