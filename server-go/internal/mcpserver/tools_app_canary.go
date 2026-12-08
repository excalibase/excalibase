package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
)

const (
	argDeployID   = "deploy_id"
	resultDeploy  = "deploy"
	headerIfMatch = "If-Match"
)

// versionHeader makes a write at the app version read, so a change made meanwhile is refused.
func versionHeader(version int) http.Header {
	return http.Header{headerIfMatch: {strconv.Itoa(version)}}
}

// canaryDeployArgs names the canary deploy a promote or an abort ends (EXC-919).
type canaryDeployArgs struct {
	appArgs
	DeployID string `json:"deploy_id" jsonschema:"the canary deploy: the deploy get_deploy_status shows in state canary"`
}

// promoteDeployArgs adds the app version the caller decided on, so a change made since is refused.
type promoteDeployArgs struct {
	canaryDeployArgs
	AppVersion int `json:"app_version" jsonschema:"the app's version (app.version) from the get_deploy_status answer the decision to promote was made on"`
}

type canaryDeployResult struct {
	deployResultView
	Spec struct {
		URL    string `json:"url"`
		Report struct {
			Strategy *struct {
				StandbyUntil    *time.Time `json:"standbyUntil"`
				StandbyDeployID string     `json:"standbyDeployId"`
			} `json:"strategy"`
		} `json:"report"`
	} `json:"spec"`
}

// canaryDeployPaths are the app's path and its canary deploy's.
func canaryDeployPaths(c *call, in canaryDeployArgs) (app, deploy string, err error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return "", "", err
	}
	if app, err = appPath(projectID, in.AppID); err != nil {
		return "", "", err
	}
	deployID, err := segment(argDeployID, in.DeployID)
	if err != nil {
		return "", "", err
	}
	return app, app + "/deploys/" + deployID, nil
}

func promoteDeploy(ctx context.Context, c *call, in promoteDeployArgs) (any, error) {
	_, path, err := canaryDeployPaths(c, in.canaryDeployArgs)
	if err != nil {
		return nil, err
	}
	if in.AppVersion <= 0 {
		return nil, errors.New("app_version is required: pass app.version from the get_deploy_status answer you decided on")
	}
	var raw canaryDeployResult
	header := versionHeader(in.AppVersion)
	if err := c.do(ctx, request{method: http.MethodPost, path: path + "/promote", header: header}, &raw); err != nil {
		return nil, err
	}
	raw.URL = raw.Spec.URL
	out := map[string]any{resultDeploy: raw.deployResultView, "next": "all traffic now goes to this deploy; switch_back_app returns to the previous version while it stays warm"}
	if strategy := raw.Spec.Report.Strategy; strategy != nil {
		out["standbyUntil"], out["standbyDeployId"] = strategy.StandbyUntil, strategy.StandbyDeployID
	}
	return out, nil
}

func abortDeploy(ctx context.Context, c *call, in canaryDeployArgs) (any, error) {
	_, path, err := canaryDeployPaths(c, in)
	if err != nil {
		return nil, err
	}
	var raw canaryDeployResult
	if err := c.do(ctx, request{method: http.MethodPost, path: path + "/abort"}, &raw); err != nil {
		return nil, err
	}
	raw.URL = raw.Spec.URL
	return map[string]any{resultDeploy: raw.deployResultView, "next": "all traffic goes to the version that served before the canary"}, nil
}
