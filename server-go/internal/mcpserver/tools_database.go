package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

type sqlArgs struct {
	projectArg
	Query     string `json:"query" jsonschema:"one SQL statement; on a MySQL project, one or more statements separated by semicolons"`
	CheckOnly bool   `json:"check_only,omitempty" jsonschema:"true only reads the SQL for what it would lock or break and returns advice and a safer version (safeQuery); nothing runs"`
}

type migrationArgs struct {
	projectArg
	Name        string `json:"name" jsonschema:"a short snake_case name, e.g. add_orders_table"`
	SQL         string `json:"sql" jsonschema:"the migration's SQL"`
	Version     string `json:"version,omitempty" jsonschema:"an optional version, e.g. a timestamp"`
	Description string `json:"description,omitempty"`
	CheckOnly   bool   `json:"check_only,omitempty" jsonschema:"true reads the migration against the history (needs a version): pending, applied, drifted when that version was applied with other SQL, or outcome unknown when the database cannot say whether an earlier run committed, plus the checker's advice; nothing runs"`
}

type permissionArgs struct {
	projectArg
	Table      string         `json:"table" jsonschema:"schema-qualified table, e.g. public.orders; on a MySQL or DocumentDB project the schema is its database, e.g. app.orders"`
	Role       string         `json:"role" jsonschema:"the API role, e.g. anon, user or a custom role"`
	Operation  string         `json:"operation" jsonschema:"select, insert, update or delete"`
	Permission map[string]any `json:"permission,omitempty" jsonschema:"the permission in Hasura's shape: select {filter, columns, limit, allowAggregations}; insert {check, columns, set}; update {filter, check, columns, set}; delete {filter}. filter and check are required where listed: use {} for every row/any new values"`
	Remove     bool           `json:"remove,omitempty" jsonschema:"true removes the permission instead of setting it"`
}

func databaseTools() []entry {
	return []entry{
		tool("execute_sql", "Run one SQL statement on the project's database. Rows come back as data. "+
			"On a MySQL project it runs a script of one or more statements (a migration: MySQL projects have no migration history yet) "+
			"and returns the last result set; SELECTs stop after max_execution_time. MySQL DDL is not transactional: "+
			"each statement commits as it runs, so a failed migration is not rolled back and what ran before the failure stays. "+
			"The answer lists any advice (advice, safeQuery): statements that lock a table or break the application, with a safer version; "+
			"check_only reads the SQL for that advice without running it. "+
			"While backfills are on, an UPDATE that is not narrowed to a few rows carries a backfill offer in its advice only when nothing ran (check_only) or the database server refused a single statement (a lock timeout, say): the request start_backfill takes, prefilled and not run. After it ran, or if the connection was lost, the advice is the plain warning: never run an UPDATE that may have applied again as a backfill."+confirmDatabaseText, writeTool, executeSQL),
		tool("execute_sql", "Run one read-only SQL statement on the project's database, in a read-only transaction. Rows come back as data.", readOnlyVariant, executeReadOnlySQL),
		tool("list_migrations", "List the migration history of the project's database: version, name, checksum, status, who applied it and when. Postgres only: a MySQL project is refused.", readTool, listMigrations),
		tool("apply_migration", "Apply a SQL migration to the project's database and record it in the migration history. With a version, a version already applied is refused (409), and so is one applied with other SQL (an edited migration); a versioned script runs as one transaction and a failure leaves nothing of it, so one with its own BEGIN, COMMIT, ROLLBACK or SAVEPOINT is refused (400), and migrations on one database run one at a time. check_only (needs a version) reads it against the history without running it. The answer lists any advice (advice, safeQuery): statements that lock a table or break the application, with a safer version; the migration still runs as written, and once it has applied the advice is a warning about what it did, not something to run again (no backfill offer, no safeQuery for a script with a bulk UPDATE or DELETE). A migration that takes longer than 20 seconds runs in the background: this tool waits for it until about 80 seconds have passed and answers its final record, or the record with status RUNNING, its id and a note when it is still going; it is not stopped, so do not run it again. Postgres only: a MySQL project is refused (use execute_sql)."+confirmDatabaseText, writeTool, applyMigration),
		tool("list_permissions", "The project's API permissions: which role may select, insert, update or delete which rows and columns of each table, and which functions are tracked.", readTool, listPermissions),
		tool("set_permission", "Set or remove one API permission for a (table, role, operation). A table a role has no permission for is hidden from that role. "+
			"anon is anyone: what it may do is open to a request with no sign-in, with or without a key. "+
			"A page's anon role needs select with every column the page reads. "+
			"The table, its columns and the relationship names in a filter are checked against the live schema (get_graphql_schema lists them); "+
			"a name the database does not have is refused with the engine's permission_invalid reason. "+
			"On a DocumentDB project whose collections are declared, the table is <database>.<collection> and the permission is checked against the declared collections and fields instead: "+
			"a collection or field that is not declared, or a rule the document engine cannot enforce (a row limit, _not, a relationship or nested group), is refused with 422 naming it, and nothing is saved. "+
			"On a DocumentDB project a write that meets a running project operation, or a paused project, answers 409: retry. Declaring collections is refused with 422 while a saved rule would stop being valid: remove or correct that rule first. "+
			"Who reads one live collection is also a single call, PUT /api/provision/{projectId}/documentdb/collections/{collection}/readers/ with {\"readers\":\"nobody\"|\"users\"|\"public\"}: it replaces every select rule of that collection. "+
			"Switching a collection on (PUT .../documentdb/collections/{collection}) answers 409 when it is on already. No tool here declares collections. "+countNeedsAggregations, writeTool, setPermission),
	}
}

func executeSQL(ctx context.Context, c *call, in sqlArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	route := "/query"
	if in.CheckOnly {
		route = "/check"
	}
	var label writeLabel
	if !in.CheckOnly {
		if label, err = labelBeforeWrite(ctx, c, projectID); err != nil {
			return nil, err
		}
	}
	var result schema.QueryResult
	if err := c.send(ctx, http.MethodPost, schemaAPI+projectID+route, nil, map[string]string{"query": in.Query}, &result); err != nil {
		return nil, err
	}
	out, err := queryOutput(result)
	if err == nil && !in.CheckOnly {
		out = label.annotate(out)
	}
	if err == nil && in.CheckOnly {
		advice := result.Advice
		if advice == nil {
			advice = []migrationcheck.Finding{}
		}
		out.(map[string]any)["advice"] = advice
	}
	return out, err
}

func executeReadOnlySQL(ctx context.Context, c *call, in sqlArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if in.CheckOnly {
		return nil, fmt.Errorf("check_only needs a read-write connection: this one is read-only")
	}
	if len(in.Query) > schema.MaxReadOnlySQL {
		return nil, fmt.Errorf("read-only SQL is limited to %d bytes", schema.MaxReadOnlySQL)
	}
	var result schema.QueryResult
	if err := c.get(ctx, schemaAPI+projectID+"/query", url.Values{"sql": {in.Query}}, &result); err != nil {
		return nil, err
	}
	return queryOutput(result)
}

func queryOutput(result schema.QueryResult) (any, error) {
	if result.Error != "" {
		refusal := "the database refused the statement: " + result.Error
		if result.Notice != "" {
			refusal += ". " + result.Notice
		}
		if result.Guide != "" {
			refusal += " Guide: " + result.Guide
		}
		return nil, errors.New(refusal)
	}
	rows := result.Rows
	if rows == nil {
		rows = [][]interface{}{}
	}
	out := map[string]any{
		"columns": result.Columns, "rows": rows, "truncated": result.Truncated,
		"command": result.Command, "affectedRows": result.AffectedRows,
	}
	if result.Notice != "" {
		out["notice"] = result.Notice
	}
	if len(result.Advice) > 0 {
		out["advice"] = result.Advice
		out["safeQuery"] = result.SafeQuery
	}
	return out, nil
}

func listMigrations(ctx context.Context, c *call, in projectArg) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var migrations []domain.MigrationRecord
	if err := c.get(ctx, provisionAPI+projectID+"/migrations/", nil, &migrations); err != nil {
		return nil, err
	}
	if migrations == nil {
		migrations = []domain.MigrationRecord{}
	}
	return map[string]any{"migrations": migrations}, nil
}

func checkMigration(ctx context.Context, c *call, projectID string, request domain.MigrationRequest) (any, error) {
	if strings.TrimSpace(request.Version) == "" {
		return nil, fmt.Errorf("check_only needs a version")
	}
	var plan struct {
		Migrations []domain.MigrationPlanItem `json:"migrations"`
	}
	body := map[string]any{"migrations": []domain.MigrationRequest{request}}
	if err := c.send(ctx, http.MethodPost, provisionAPI+projectID+"/migrations/pending", nil, body, &plan); err != nil {
		return nil, err
	}
	if len(plan.Migrations) != 1 {
		return nil, fmt.Errorf("the migration check answered %d items, want 1", len(plan.Migrations))
	}
	out := map[string]any{"check": plan.Migrations[0]}
	if item := plan.Migrations[0]; len(item.Advice) > 0 {
		out["advice"] = item.Advice
		out["safeQuery"] = item.SafeSQL
	}
	return out, nil
}

func applyMigration(ctx context.Context, c *call, in migrationArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Name) == "" || strings.TrimSpace(in.SQL) == "" {
		return nil, fmt.Errorf("name and sql are required")
	}
	label, err := labelBeforeWrite(ctx, c, projectID)
	if err != nil {
		return nil, err
	}
	request := domain.MigrationRequest{Version: in.Version, Name: in.Name, Description: in.Description, SQL: in.SQL}
	if in.CheckOnly {
		return checkMigration(ctx, c, projectID, request)
	}
	var record domain.MigrationRecord
	// The watch is counted from here: the POST's own wait is part of the time the caller hears nothing.
	watchUntil := time.Now().Add(migrationWatchLimit)
	if err := c.send(ctx, http.MethodPost, provisionAPI+projectID+"/migrations/", nil, request, &record); err != nil {
		return nil, err
	}
	out := map[string]any{"migration": record}
	if record.Status == migrationStatusRunning {
		watchCtx, cancel := context.WithDeadline(ctx, watchUntil)
		defer cancel()
		final, note := watchMigration(watchCtx, c, projectID, record)
		out["migration"] = final
		record = final
		if note != "" {
			out["note"] = note
		}
	}
	if len(record.Advice) > 0 {
		out["advice"] = record.Advice
		out["safeQuery"] = record.SafeSQL
	}
	return label.annotate(out), nil
}

func listPermissions(ctx context.Context, c *call, in projectArg) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var document json.RawMessage
	if err := c.get(ctx, provisionAPI+projectID+"/permissions/", nil, &document); err != nil {
		return nil, err
	}
	out := map[string]any{permissionsKey: document}
	if stale := droppedTables(ctx, c, projectID, document); len(stale) > 0 {
		out["droppedTables"] = stale
		out["droppedNote"] = "Permissions are stored for these, but the schema has no table or view of that name: if one was dropped, a new table " +
			"with the same name would get them, so remove each with set_permission remove: true. A materialized view or foreign table is " +
			"not listed as a table, so leave its permissions alone."
	}
	return out, nil
}

// droppedTables lists the permissioned tables the database no longer has. A
// schema whose tables cannot be read flags nothing rather than guess.
func droppedTables(ctx context.Context, c *call, projectID string, document json.RawMessage) []string {
	var parsed struct {
		Tables []struct {
			Table string `json:"table"`
		} `json:"tables"`
	}
	if json.Unmarshal(document, &parsed) != nil {
		return nil
	}
	existing := map[string]map[string]bool{}
	var stale []string
	for _, entry := range parsed.Tables {
		schemaName, table, ok := strings.Cut(entry.Table, ".")
		if !ok {
			continue
		}
		if _, read := existing[schemaName]; !read {
			existing[schemaName] = tableNames(ctx, c, projectID, schemaName)
		}
		names := existing[schemaName]
		if names != nil && !names[table] && !slices.Contains(stale, entry.Table) {
			stale = append(stale, entry.Table)
		}
	}
	return stale
}

func tableNames(ctx context.Context, c *call, projectID, schemaName string) map[string]bool {
	var tables []struct {
		Name   string `json:"name"`
		Schema string `json:"schema"`
	}
	if err := c.get(ctx, schemaAPI+projectID+"/tables", url.Values{"schema": {schemaName}}, &tables); err != nil {
		return nil
	}
	names := make(map[string]bool, len(tables))
	for _, table := range tables {
		// A MySQL project answers public with its database's tables.
		if table.Schema == "" || table.Schema == schemaName {
			names[table.Name] = true
		}
	}
	return names
}

func setPermission(ctx context.Context, c *call, in permissionArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	path, err := permissionPath(projectID, in)
	if err != nil {
		return nil, err
	}
	if in.Remove {
		if err := c.send(ctx, http.MethodDelete, path, nil, nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"removed": true, "table": in.Table, "role": in.Role, "operation": in.Operation}, nil
	}
	if in.Permission == nil {
		return nil, fmt.Errorf("permission is required unless remove is true")
	}
	var saved json.RawMessage
	if err := c.send(ctx, http.MethodPut, path, nil, in.Permission, &saved); err != nil {
		return nil, err
	}
	return map[string]any{"table": in.Table, "role": in.Role, "operation": in.Operation, "permission": saved}, nil
}

func permissionPath(projectID string, in permissionArgs) (string, error) {
	table, err := segment("table", in.Table)
	if err != nil {
		return "", err
	}
	role, err := segment("role", in.Role)
	if err != nil {
		return "", err
	}
	operation, err := segment("operation", in.Operation)
	if err != nil {
		return "", err
	}
	return provisionAPI + projectID + "/permissions/tables/" + table + "/roles/" + role + "/" + operation, nil
}

const migrationStatusRunning = "RUNNING"

// migrationPollEvery and migrationWatchLimit: a migration the service runs in the background is read again every few
// seconds, until the whole call is 80 s old. A call that sends no byte is cut at about 100 s by the proxy in front.
// Variables so tests can shorten them.
var (
	migrationPollEvery  = 3 * time.Second
	migrationWatchLimit = 80 * time.Second
)

// maxStatusFailures is how many status reads in a row may fail before the watch ends.
const maxStatusFailures = 3

// watchMigration waits for a RUNNING migration to end, and returns its final record. When ctx ends first, or
// the status cannot be read, it returns the last record with a note that names the run, so it is never lost.
func watchMigration(ctx context.Context, c *call, projectID string, record domain.MigrationRecord) (domain.MigrationRecord, string) {
	ticker := time.NewTicker(migrationPollEvery)
	defer ticker.Stop()
	failures := 0
	for record.Status == migrationStatusRunning {
		select {
		case <-ctx.Done():
			return record, stillRunningNote(record.ID)
		case <-ticker.C:
		}
		var latest domain.MigrationRecord
		if err := c.get(ctx, provisionAPI+projectID+"/migrations/"+url.PathEscape(record.ID), nil, &latest); err != nil {
			if failures++; failures >= maxStatusFailures {
				return record, stillRunningNote(record.ID)
			}
			continue
		}
		failures = 0
		record = latest
	}
	return record, ""
}

func stillRunningNote(id string) string {
	return "The migration " + id + " is still running in the background; it keeps going and is not stopped. " +
		"Call list_migrations to see when it ends, and do not run it again."
}
