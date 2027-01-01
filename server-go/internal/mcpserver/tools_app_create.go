package mcpserver

import (
	"context"
	"net/http"
	"net/url"
)

const (
	defaultAppPort = 8080
	// statusNotDeployed is what a client sees for an app no deploy has run:
	// the stored status of a new app reads as if a rollout were under way.
	statusNotDeployed = "NOT_DEPLOYED"
	statusCreated     = "PROVISIONING"
	nextDeploy        = "call deploy_app to run it (no image needed: it deploys the image the app names)"
)

type createAppArgs struct {
	projectArg
	Name            string   `json:"name" jsonschema:"the app's name; it becomes part of its public address"`
	Image           string   `json:"image" jsonschema:"the image to run, e.g. ghcr.io/team/web:main; a tag is pinned to its digest on deploy"`
	Port            int      `json:"port,omitempty" jsonschema:"the port the image serves HTTP on; 8080 when left out"`
	HealthCheckPath string   `json:"health_check_path,omitempty" jsonschema:"a path that answers 200 when the app is ready, e.g. /healthz"`
	StartCommand    []string `json:"start_command,omitempty" jsonschema:"the words that replace the image's CMD, e.g. [\"node\",\"server.js\"]; the image's own when left out"`
	// The deploy checks of update_app (EXC-907), so an app can have them from its first deploy.
	PreDeployCommand        []string `json:"pre_deploy_command,omitempty" jsonschema:"arguments that replace the image's CMD in a one-off container of the new image, run with the app's variables before a deploy switches, e.g. [\"npm\",\"run\",\"migrate\"]; if it fails the deploy stops and the previous one keeps serving"`
	PreDeployTimeoutSeconds int      `json:"pre_deploy_timeout_seconds,omitempty" jsonschema:"how long the pre-deploy command may run, 10 to 1800; the default is 300"`
	DeployStrategy          string   `json:"deploy_strategy,omitempty" jsonschema:"rolling (the default), blue-green (the new version starts beside the old and one switch moves traffic, with the old copies kept warm for standby_minutes) or canary (a few new copies take canary_percent of the traffic until promote_deploy or abort_deploy); both need their feature on and no disk"`
	StandbyMinutes          int      `json:"standby_minutes,omitempty" jsonschema:"how long a blue-green switch keeps the old copies running; the platform default of 15 minutes when left out, capped by the platform"`
	CanaryPercent           int      `json:"canary_percent,omitempty" jsonschema:"with deploy_strategy canary: the share of traffic, 1 to 50, the new version takes until promote_deploy or abort_deploy; it is reached by running new copies beside the app's, so it is rounded to what the copies give (one copy when left out)"`
	CanaryHoldMinutes       int      `json:"canary_hold_minutes,omitempty" jsonschema:"with deploy_strategy canary: how long, 5 to 120, a canary runs before it is aborted unless promoted; 30 when left out"`
	DeployTimeoutSeconds    int      `json:"deploy_timeout_seconds,omitempty" jsonschema:"how long a deploy may take to become healthy before it is marked failed and the previous deploy kept, 30 to 1800; the platform default when left out"`
}

// createApp creates a public web app through the same route and plan limits
// as Studio.
func createApp(ctx context.Context, c *call, in createAppArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	port := in.Port
	if port == 0 {
		port = defaultAppPort
	}
	body := map[string]any{"name": in.Name, "image": in.Image, "port": port, "replicas": 1}
	if in.HealthCheckPath != "" {
		body["healthCheckPath"] = in.HealthCheckPath
	}
	if len(in.StartCommand) > 0 {
		body["args"] = in.StartCommand
	}
	if len(in.PreDeployCommand) > 0 {
		body["preDeployCommand"] = in.PreDeployCommand
	}
	if in.PreDeployTimeoutSeconds != 0 {
		body["preDeployTimeoutSeconds"] = in.PreDeployTimeoutSeconds
	}
	if in.DeployStrategy != "" {
		body["deployStrategy"] = in.DeployStrategy
	}
	if in.StandbyMinutes != 0 {
		body["standbyMinutes"] = in.StandbyMinutes
	}
	if in.CanaryPercent != 0 {
		body["canaryPercent"] = in.CanaryPercent
	}
	if in.CanaryHoldMinutes != 0 {
		body["canaryHoldMinutes"] = in.CanaryHoldMinutes
	}
	if in.DeployTimeoutSeconds != 0 {
		body["deployTimeoutSeconds"] = in.DeployTimeoutSeconds
	}
	var app appView
	if err := c.send(ctx, http.MethodPost, projectsAPI+projectID+"/apps/", nil, body, &app); err != nil {
		return nil, err
	}
	app.Status = statusNotDeployed
	return map[string]any{"app": app, "next": nextDeploy}, nil
}

type corsList struct {
	AllowedOrigins []string `json:"allowedOrigins"`
	AllowWildcard  bool     `json:"allowWildcard"`
}

// markNotDeployed reports an app that no deploy has run as NOT_DEPLOYED.
func markNotDeployed(ctx context.Context, c *call, projectID string, app *appView) (bool, error) {
	if app.Status != statusCreated {
		return false, nil
	}
	path, err := appPath(projectID, app.ID)
	if err != nil {
		return false, err
	}
	var deploys []map[string]any
	if err := c.get(ctx, path+"/deploys", url.Values{"limit": {"1"}}, &deploys); err != nil {
		return false, err
	}
	if len(deploys) > 0 {
		return false, nil
	}
	app.Status = statusNotDeployed
	return true, nil
}

func (createAppArgs) enums() map[string][]any {
	return map[string][]any{"deploy_strategy": strategyChoices}
}
