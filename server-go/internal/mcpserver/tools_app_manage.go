package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
)

type envSetting struct {
	Name  string `json:"name" jsonschema:"the variable's name, e.g. LOG_LEVEL"`
	Value string `json:"value" jsonschema:"its literal value; a secret goes through set_app_secret, which stores it in the project's vault"`
}

type updateAppArgs struct {
	appArgs
	Image                   string       `json:"image,omitempty" jsonschema:"a new image or tag to run; takes effect on the next deploy_app"`
	Port                    int          `json:"port,omitempty" jsonschema:"the port the image serves HTTP on"`
	Replicas                *int         `json:"replicas,omitempty" jsonschema:"how many copies run, 0 to 3 within the plan; 0 stops the app"`
	HealthCheckPath         string       `json:"health_check_path,omitempty" jsonschema:"a path that answers 200 when the app is ready"`
	SetEnv                  []envSetting `json:"set_env,omitempty" jsonschema:"literal environment variables to add or replace by name; the others are kept"`
	RemoveEnv               []string     `json:"remove_env,omitempty" jsonschema:"names of environment variables to remove"`
	DatabaseEnv             []string     `json:"database_env,omitempty" jsonschema:"variables to fill from the project's own database at deploy time, e.g. DATABASE_URL (Postgres: DATABASE_URL, PGHOST, PGPORT, PGDATABASE, PGUSER, PGPASSWORD; MySQL: DATABASE_URL, MYSQL_HOST, MYSQL_PORT, MYSQL_DATABASE, MYSQL_USER, MYSQL_PASSWORD, MYSQL_SSL_CA, the CA PEM a client verifies the server with); the credential never passes through MCP"`
	StartCommand            []string     `json:"start_command,omitempty" jsonschema:"the words that replace the image's CMD, e.g. [\"node\",\"server.js\"]; an empty list goes back to the image's own; a roll back keeps the command of its version"`
	PreDeployCommand        []string     `json:"pre_deploy_command,omitempty" jsonschema:"arguments that replace the image's CMD in a one-off container of the new image, run with the app's variables before a deploy switches, e.g. [\"npm\",\"run\",\"migrate\"]; if it fails the deploy stops and the previous one keeps serving; an empty list removes it"`
	PreDeployTimeoutSeconds *int         `json:"pre_deploy_timeout_seconds,omitempty" jsonschema:"how long the pre-deploy command may run, 10 to 1800; 0 is the default of 300"`
	DeployTimeoutSeconds    *int         `json:"deploy_timeout_seconds,omitempty" jsonschema:"how long a deploy may take to become healthy before it is marked failed and the previous deploy kept, 30 to 1800; 0 is the platform default"`
	DeployStrategy          *string      `json:"deploy_strategy,omitempty" jsonschema:"how a deploy reaches traffic: rolling (the default); blue-green, which starts the new version beside the old, switches all traffic at once when every copy is ready, and keeps the old copies warm for standby_minutes; or canary, where a few new copies take canary_percent of the traffic until promote_deploy or abort_deploy; both need their feature on and an app with no disk"`
	CanaryPercent           *int         `json:"canary_percent,omitempty" jsonschema:"with deploy_strategy canary: the share of traffic, 1 to 50, the new version takes until promote_deploy or abort_deploy; it is reached by running new copies beside the app's, so it is rounded to what the copies give; 0 means one copy"`
	CanaryHoldMinutes       *int         `json:"canary_hold_minutes,omitempty" jsonschema:"with deploy_strategy canary: how long, 5 to 120, a canary runs before it is aborted unless promoted; 0 means 30"`
	StandbyMinutes          *int         `json:"standby_minutes,omitempty" jsonschema:"how long a blue-green switch keeps the old copies running; 0 is the platform default of 15 minutes, and the platform caps it (60 by default); where usage is metered the warm copies are billed to the organization's credit"`
	// databaseName names the project database database_env reads from; bind_app_database sets it.
	databaseName   string
	PrivateNetwork *bool `json:"private_network,omitempty" jsonschema:"let the project's apps reach each other by name; a project-wide switch that needs the admin role"`
}

func appManageTools() []entry {
	return []entry{
		tool("update_app", "Change a container app's image or tag, port, replicas (within the plan), health check path, start command, a pre-deploy command (for example migrations: it runs once before traffic moves, and a failure keeps the previous deploy serving), how long a deploy may take, environment variables, the database variables it reads (database_env, e.g. DATABASE_URL for a backend), or the project's private network between apps. "+
			"Only what you pass changes; variables not named are kept and secrets stay as they are. A change reaches the running app on the next deploy_app.", writeTool, updateApp),
		tool("delete_app", "Delete one container app: it stops, and the CORS origins added for it (its own address, its custom domains) go with it. Other apps, the database and the rest of the CORS list are untouched. "+
			"An app that has a disk is refused: its data would be lost, so that one is deleted in Studio. "+diskNote+confirmNote, writeTool, deleteApp),
	}
}

// storedApp is the app as the route holds it, with the env the tool views hide.
type storedApp struct {
	appView
	Env []json.RawMessage `json:"env"`
}

func (in updateAppArgs) changesApp() bool {
	return in.Image != "" || in.Port != 0 || in.Replicas != nil || in.HealthCheckPath != "" || in.StartCommand != nil || in.changesEnv() || in.changesDeployPolicy()
}

func (in updateAppArgs) changesDeployPolicy() bool {
	return in.PreDeployCommand != nil || in.PreDeployTimeoutSeconds != nil || in.DeployTimeoutSeconds != nil || in.DeployStrategy != nil || in.StandbyMinutes != nil ||
		in.CanaryPercent != nil || in.CanaryHoldMinutes != nil
}

func (in updateAppArgs) changesEnv() bool {
	return len(in.SetEnv) > 0 || len(in.RemoveEnv) > 0 || len(in.DatabaseEnv) > 0
}

func updateApp(ctx context.Context, c *call, in updateAppArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	path, err := appPath(projectID, in.AppID)
	if err != nil {
		return nil, err
	}
	if !in.changesApp() && in.PrivateNetwork == nil {
		return nil, errors.New("nothing to change: pass image, port, replicas, health_check_path, start_command, pre_deploy_command, pre_deploy_timeout_seconds, deploy_timeout_seconds, deploy_strategy, standby_minutes, set_env, remove_env, database_env or private_network")
	}
	out := map[string]any{}
	if in.changesApp() {
		app, err := patchApp(ctx, c, projectID, path, in)
		if err != nil {
			return nil, err
		}
		if _, err := markNotDeployed(ctx, c, projectID, &app.appView); err != nil {
			out["statusError"] = "the change is stored, but whether the app has been deployed could not be read: " + err.Error()
		}
		out["app"] = app.appView
		out["next"] = "the change is stored; call deploy_app to run it"
	}
	if in.PrivateNetwork != nil {
		var network map[string]any
		body := map[string]bool{"privateNetwork": *in.PrivateNetwork}
		if err := c.send(ctx, http.MethodPut, projectsAPI+projectID+"/app-network/", nil, body, &network); err != nil {
			if out["app"] != nil {
				return nil, fmt.Errorf("the app's settings were stored, but the private network was not changed: %w", err)
			}
			return nil, err
		}
		out["privateNetwork"] = network["privateNetwork"]
	}
	return out, nil
}

// patchApp reads the app, builds a partial body, and sends it at the version
// it read, so a change made meanwhile is refused rather than overwritten.
func patchApp(ctx context.Context, c *call, projectID, path string, in updateAppArgs) (storedApp, error) {
	var references []json.RawMessage
	if len(in.DatabaseEnv) > 0 {
		var err error
		if references, err = databaseReferences(ctx, c, projectID, in); err != nil {
			return storedApp{}, err
		}
	}
	var current storedApp
	if err := c.get(ctx, path+"/", nil, &current); err != nil {
		return current, err
	}
	body := map[string]any{}
	if in.Image != "" {
		body["image"] = in.Image
	}
	if in.Port != 0 {
		body["port"] = in.Port
	}
	if in.Replicas != nil {
		body["replicas"] = *in.Replicas
	}
	if in.HealthCheckPath != "" {
		body["healthCheckPath"] = in.HealthCheckPath
	}
	if in.StartCommand != nil {
		body["args"] = in.StartCommand
	}
	if in.PreDeployCommand != nil {
		body["preDeployCommand"] = in.PreDeployCommand
	}
	if in.PreDeployTimeoutSeconds != nil {
		body["preDeployTimeoutSeconds"] = *in.PreDeployTimeoutSeconds
	}
	if in.DeployTimeoutSeconds != nil {
		body["deployTimeoutSeconds"] = *in.DeployTimeoutSeconds
	}
	if in.DeployStrategy != nil {
		body["deployStrategy"] = *in.DeployStrategy
	}
	if in.StandbyMinutes != nil {
		body["standbyMinutes"] = *in.StandbyMinutes
	}
	if in.CanaryPercent != nil {
		body["canaryPercent"] = *in.CanaryPercent
	}
	if in.CanaryHoldMinutes != nil {
		body["canaryHoldMinutes"] = *in.CanaryHoldMinutes
	}
	if in.changesEnv() {
		env, err := mergeEnv(current.Env, in.SetEnv, append(slices.Clone(in.RemoveEnv), in.DatabaseEnv...))
		if err != nil {
			return current, err
		}
		body["env"] = append(env, references...)
	}
	header := http.Header{"If-Match": {strconv.Itoa(current.Version)}}
	var updated storedApp
	err := c.do(ctx, request{method: http.MethodPatch, path: path + "/", body: body, header: header}, &updated)
	return updated, err
}

// mergeEnv keeps every stored variable (secrets and references included, as
// the route holds them) except those removed or replaced, then adds the
// literals named.
func mergeEnv(stored []json.RawMessage, set []envSetting, remove []string) ([]json.RawMessage, error) {
	dropped := map[string]bool{}
	for _, name := range remove {
		dropped[name] = true
	}
	for _, variable := range set {
		if variable.Name == "" {
			return nil, errors.New("set_env needs a name for every variable")
		}
		dropped[variable.Name] = true
	}
	merged := make([]json.RawMessage, 0, len(stored)+len(set))
	for _, raw := range stored {
		var named struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &named); err != nil {
			return nil, errors.New("the app's stored environment could not be read")
		}
		if !dropped[named.Name] {
			merged = append(merged, raw)
		}
	}
	for _, variable := range set {
		literal, err := json.Marshal(map[string]string{"name": variable.Name, "kind": "literal", "value": variable.Value})
		if err != nil {
			return nil, err
		}
		merged = append(merged, literal)
	}
	return merged, nil
}

type deleteAppArgs struct {
	appArgs
	confirmArg
}

func deleteApp(ctx context.Context, c *call, in deleteAppArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	path, err := appPath(projectID, in.AppID)
	if err != nil {
		return nil, err
	}
	preview, err := c.guard(ctx, destruction{
		tool: "delete_app", target: confirmTarget{projectID, in.AppID}, token: in.ConfirmationToken,
		describe: func(ctx context.Context) (string, error) {
			var app appView
			if err := c.get(ctx, path+"/", nil, &app); err != nil {
				return "", err
			}
			return fmt.Sprintf("the container app %q (%s): it stops, its image %s with %d replica(s) is no longer run, its public URL %s stops answering, and the CORS origins added for it are removed",
				app.Name, app.ID, app.Image, app.Replicas, orNone(app.URL)), nil
		},
	})
	if preview != nil || err != nil {
		return preview, err
	}
	if err := c.send(ctx, http.MethodDelete, path+"/", nil, nil, nil); err != nil {
		return nil, err
	}
	return map[string]any{
		"deleted": in.AppID,
		"note":    "Only this app was deleted, with the CORS origins it added; list_cors_origins shows what is left (changes reach the data plane within about a minute).",
	}, nil
}

// strategyChoices are the values deploy_strategy takes; empty clears it back to the default.
var strategyChoices = []any{"rolling", "blue-green", "canary", ""}

func (updateAppArgs) enums() map[string][]any {
	return map[string][]any{"deploy_strategy": strategyChoices}
}
