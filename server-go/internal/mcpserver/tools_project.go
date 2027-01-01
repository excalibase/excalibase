package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

type projectArg struct {
	ProjectID string `json:"project_id,omitempty" jsonschema:"the project id; may be left out when the connection is limited to one project"`
}

type noArgs struct{}

type projectSummary struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName,omitempty"`
	Status      string `json:"status,omitempty"`
	OrgID       string `json:"orgId,omitempty"`
	NoDatabase  bool   `json:"noDatabase,omitempty"`
	// DatabaseState is DOWN or UNKNOWN when a running database is not seen running (EXC-1202).
	DatabaseState string `json:"databaseState,omitempty"`
	// Database and Container are set only for a database whose project holds more than one (EXC-946): its name beside
	// its id, and the project with every database in it.
	Database  *databaseLabel  `json:"database,omitempty"`
	Container *containerLabel `json:"container,omitempty"`
}

// summaryRow is a project as the list route answers it.
type summaryRow struct {
	projectSummary
	DatabaseName string `json:"databaseName"`
}

type sdkKey struct {
	ID        int64  `json:"id"`
	KeyPrefix string `json:"keyPrefix"`
	KeyType   string `json:"keyType"`
	Name      string `json:"name"`
}

type createKeyArgs struct {
	projectArg
	Name string `json:"name" jsonschema:"a name for the key, e.g. web"`
}

func projectTools() []entry {
	return []entry{
		tool("list_projects", "List the projects this connection can reach, with their ids and status. databaseState, when present, is DOWN (no copy of the database is running) or UNKNOWN (it cannot be read); status then still says what was asked for. A project that holds more than one database lists each with a database block (its name beside its id) and a container block (the project and all its databases): "+confirmDatabaseText[1:], readTool, listProjects),
		tool("get_project_info", "Endpoints for the project's GraphQL, REST, auth and realtime APIs, its publishable SDK keys, its CORS origins, "+
			"the GraphQL root field names of its public tables, how end users register and sign in, the realtime protocol, "+
			"how permissions name the signed-in user, and a setup snippet for @excalibase/sdk. Read it before writing a page.", readTool, getProjectInfo),
		tool("create_publishable_key", "Create a publishable SDK key (role anon, safe to ship in a browser bundle). The full key is returned once.", writeTool, createPublishableKey),
	}
}

func listProjects(ctx context.Context, c *call, _ noArgs) (any, error) {
	var rows []summaryRow
	if err := c.get(ctx, provisionAPI, nil, &rows); err != nil {
		return nil, err
	}
	groups, err := siblingGroups(ctx, c)
	if err != nil {
		return nil, err
	}
	visible := make([]projectSummary, 0, len(rows))
	several := false
	for _, row := range rows {
		project := row.projectSummary
		if c.caller.Project != "" && project.ProjectID != c.caller.Project {
			continue
		}
		if group := groups[project.ProjectID]; group != nil {
			label := labelOf(group, project.ProjectID)
			label.DatabaseName = row.DatabaseName
			project.Database, project.Container, several = &label, group, true
		}
		visible = append(visible, project)
	}
	if c.caller.Project != "" {
		c.project = c.caller.Project
	}
	out := map[string]any{"projects": visible}
	if several {
		out["note"] = multiDatabaseNote
	}
	return out, nil
}

func getProjectInfo(ctx context.Context, c *call, in projectArg) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var info struct {
		ProjectID          string   `json:"projectId"`
		ProjectName        string   `json:"projectName"`
		OrgSlug            string   `json:"orgSlug"`
		CorsAllowedOrigins []string `json:"corsAllowedOrigins"`
	}
	if err := c.get(ctx, projectsAPI+projectID+"/info/", nil, &info); err != nil {
		return nil, err
	}
	// Auth answers 404 unless the org segment is the project's own org slug, as the auth tools already use.
	urls := endpoints(c.settings.PublicBaseURL, info.OrgSlug, projectID)
	if c.settings.FunctionsUnavailable {
		delete(urls, endpointFunctions)
	}
	setup := sdkSetup(c.settings.PublicBaseURL, projectID)
	setup["fetchExample"] = fetchExample(urls)
	origins := currentOrigins(ctx, c, projectID, info.CorsAllowedOrigins)
	out := map[string]any{
		"projectId": projectID, "projectName": info.ProjectName,
		"endpoints":    urls,
		"sdkSetup":     setup,
		"restApi":      restGuide(urls),
		"endUserAuth":  authGuide(urls),
		permissionsKey: permissionsGuide(true),
		realtimeKey:    realtimeGuide(urls["graphql"]),
		"notInMcp":     studioOnly(c.settings.StudioURL, projectID),
		"cors": map[string]any{
			"allowedOrigins": origins,
			"note": "A browser page can call these APIs only from an origin in this list. The first deploy at an app's address " +
				"and the verification of a custom domain add theirs; add any other origin (a local dev server such as " +
				"http://localhost:5173) with add_cors_origin. " + corsPropagation,
		},
	}
	addGraphQLFields(ctx, c, projectID, out)
	if err := addDatabaseLabel(ctx, c, projectID, out); err != nil {
		return nil, err
	}
	keys, err := publishableKeys(ctx, c, projectID)
	if err != nil {
		var routeErr *RouteError
		if !errors.As(err, &routeErr) || routeErr.Status != http.StatusServiceUnavailable {
			return nil, err
		}
		// No list and no advice: an empty one reads as "none exists", and the agent would make a second key.
		out["publishableKeysError"] = routeErr.Message
		return out, nil
	}
	out["publishableKeys"] = keys
	if len(keys) == 0 {
		out["publishableKeysNote"] = "No publishable key exists yet; create one with create_publishable_key. A key's full value is shown only when it is created."
	} else {
		out["publishableKeysNote"] = "Only the prefix of an existing key can be read back; use the full key saved when it was created, or create a new one."
	}
	return out, nil
}

// currentOrigins reads the allowlist from its own route, the one the CORS
// tools edit; a caller below Developer, who cannot read it, gets the copy
// /info carries.
func currentOrigins(ctx context.Context, c *call, projectID string, fromInfo []string) []string {
	var current corsList
	if err := c.get(ctx, projectsAPI+projectID+"/cors/", nil, &current); err == nil && current.AllowedOrigins != nil {
		return current.AllowedOrigins
	}
	if fromInfo == nil {
		return []string{}
	}
	return fromInfo
}

// addGraphQLFields names the public tables' GraphQL root fields; a project
// whose tables cannot be read (no database yet) says why instead.
func addGraphQLFields(ctx context.Context, c *call, projectID string, out map[string]any) {
	var tables []schema.TableInfo
	if err := c.get(ctx, schemaAPI+projectID+"/tables", url.Values{"schema": {"public"}}, &tables); err != nil {
		out["graphqlFieldsError"] = err.Error()
		return
	}
	fields := make(map[string]rootFields, len(tables))
	for _, table := range tables {
		// A MySQL project's tables report its database as their schema.
		schemaName := table.Schema
		if schemaName == "" {
			schemaName = "public"
		}
		fields[schemaName+"."+table.Name] = graphQLFields(schemaName, table.Name, strings.EqualFold(table.Type, "VIEW"))
	}
	out["graphqlFields"] = fields
	out["graphqlNaming"] = namingRule
}

func publishableKeys(ctx context.Context, c *call, projectID string) ([]sdkKey, error) {
	var listed struct {
		Keys []sdkKey `json:"keys"`
	}
	if err := c.get(ctx, projectsAPI+projectID+"/sdk-keys/", nil, &listed); err != nil {
		return []sdkKey{}, err
	}
	keys := make([]sdkKey, 0, len(listed.Keys))
	for _, key := range listed.Keys {
		if key.KeyType == "publishable" {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// endpointFunctions names the edge functions URL in a project's endpoints.
const endpointFunctions = "functions"

func endpoints(base, orgSlug, projectID string) map[string]string {
	base = strings.TrimRight(base, "/")
	if orgSlug == "" {
		orgSlug = projectID
	}
	realtime := strings.Replace(base, "http", "ws", 1) + "/" + projectID + "/graphql"
	return map[string]string{
		"baseUrl":         base,
		"graphql":         base + "/" + projectID + "/graphql",
		"rest":            base + "/" + projectID + "/api/v1",
		"auth":            base + "/auth/" + orgSlug + "/" + projectID,
		endpointFunctions: base + "/functions/v1/" + projectID,
		"realtime":        realtime,
	}
}

func sdkSetup(base, projectID string) map[string]string {
	snippet := fmt.Sprintf(`import { createClient } from "@excalibase/sdk";

// A publishable key (esk_pub_...) is safe in pages and browser bundles: it only
// reaches what your API permissions allow.
const PUBLISHABLE_KEY = "esk_pub_...";

export const db = createClient({
  url: %q,
  projectId: %q,
  key: PUBLISHABLE_KEY,
});

await db.auth.signInWithApiKey();
const data = await db.graphql.query("{ __typename }");`, strings.TrimRight(base, "/"), projectID)
	return map[string]string{
		"install": "npm install @excalibase/sdk graphql-request",
		"snippet": snippet,
		"types":   "npx excalibase-codegen --url " + strings.TrimRight(base, "/") + " --project " + projectID + " --key <publishable key> --out src/database.types.ts",
	}
}

// fetchExample is the SDK's sign-in and one REST call with plain fetch, for a
// page built without a bundler.
func fetchExample(urls map[string]string) string {
	return fmt.Sprintf(`const KEY = "esk_pub_..."; // a publishable key, safe in a page

const signIn = await fetch(%q, {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ grant_type: "api_key", api_key: KEY }),
});
const { accessToken } = await signIn.json();

// REST: one path per table, e.g. GET <rest>/todos; POST, PATCH and DELETE write.
const rows = await fetch(%q, {
  headers: { Authorization: "Bearer " + accessToken, "X-Excalibase-Publishable-Key": KEY },
}).then((answer) => answer.json());`, urls["auth"]+"/token", urls["rest"]+"/todos")
}

func createPublishableKey(ctx context.Context, c *call, in createKeyArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	var created map[string]any
	body := map[string]string{"keyType": "publishable", "name": name}
	if err := c.send(ctx, http.MethodPost, projectsAPI+projectID+"/sdk-keys/", nil, body, &created); err != nil {
		return nil, err
	}
	return map[string]any{"key": created, "note": "Save the plaintext now; it is not shown again."}, nil
}

// permissionsKey names the permissions entry of a tool result.
const (
	permissionsKey = "permissions"
	realtimeKey    = "realtime"
)
