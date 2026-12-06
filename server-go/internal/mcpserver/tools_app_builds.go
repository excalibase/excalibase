package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

// errAppSignInFirst: the GitHub sign-in is bound to the browser that starts it, so it never starts here.
var errAppSignInFirst = errors.New("the user has to sign in with GitHub first, so the platform sees which repositories they may read; " +
	"that sign-in starts in Studio and never through MCP, because it is bound to the browser that starts it. Ask them to do it, then call connect_app_repo again")

// appBuildFailure says plainly when the install offers no git builds for apps.
func appBuildFailure(err error) error {
	var routeErr *RouteError
	switch {
	case isStatus(err, http.StatusServiceUnavailable) && errors.As(err, &routeErr) && routeErr.Message != "":
		return errors.New(routeErr.Message + ". Build the image yourself and deploy it with deploy_app")
	case isStatus(err, http.StatusNotFound):
		return errors.New("not found: the app or build does not exist, or git builds are not available on this install. " +
			"Build the image yourself and deploy it with deploy_app, or get_ci_snippet for CI")
	}
	return err
}

type connectAppRepoArgs struct {
	appArgs
	Repository     string            `json:"repository" jsonschema:"the GitHub repository as owner/name"`
	Branch         string            `json:"branch,omitempty" jsonschema:"the branch whose pushes build; the repository's default branch when left out"`
	Builder        string            `json:"builder,omitempty" jsonschema:"auto (default: a Dockerfile if the repository has one, else buildpacks), dockerfile or buildpacks"`
	RootDir        string            `json:"root_dir,omitempty" jsonschema:"the build context inside the repository, for a monorepo; left out keeps the current one for the same repository (the repository root otherwise); \".\" clears it"`
	DockerfilePath string            `json:"dockerfile_path,omitempty" jsonschema:"the Dockerfile, relative to root_dir; left out keeps the current one for the same repository (Dockerfile otherwise); \".\" clears it"`
	BuildArgs      map[string]string `json:"build_args,omitempty" jsonschema:"plain build arguments; they end up in the image's history and can appear in build logs, so never put a secret here. Left out keeps the current ones for the same repository; {} clears them"`
}

type listAppBuildsArgs struct {
	appArgs
	BuildID string `json:"build_id,omitempty" jsonschema:"one build's id, to read it with its log; logs need Developer or above"`
}

// appGitTools are dark behind appgitbuilds (EXC-547). The GitHub sign-in and the choice of repository access stay in Studio.
func appGitTools() []entry {
	return []entry{
		dark(features.AppGitBuilds, tool("connect_app_repo", "Connect a GitHub repository and branch to a container app, so every push to that branch builds an image in a sandbox and deploys it; "+
			"the first build starts at once. The user must have signed in with GitHub and installed the platform's GitHub App; if not, this says what to ask them. "+
			"Build arguments are plain values in the image's history and can appear in build logs: never pass secrets (set_app_secret is for those).", writeTool, connectAppRepo)),
		// Not dark: the route stays open with the flag off so a connection can always be removed.
		tool("disconnect_app_repo", "Stop building a container app from git: pushes no longer build it and its queued builds are cancelled. "+
			"Needs Developer. The app keeps running its last deploy.", writeTool, disconnectAppRepo),
		dark(features.AppGitBuilds, tool("rebuild_app", "Queue a build of the connected branch's latest commit now, without a push. Needs Developer; it counts toward the plan's app builds per hour. "+
			"Follow it with list_app_builds.", writeTool, rebuildApp)),
		dark(features.AppGitBuilds, tool("list_app_builds", "A container app's git builds, newest first, with their status and why one failed. "+
			"Pass build_id to read one build with its log (Developer and above, on a write-capable token: a log can print what the build was given).", readTool, listAppBuilds)),
	}
}

type appConnectionView struct {
	Repository     string   `json:"repository"`
	Branch         string   `json:"branch"`
	Builder        string   `json:"builder"`
	RootDir        string   `json:"rootDir"`
	DockerfilePath string   `json:"dockerfilePath"`
	BuildArgNames  []string `json:"buildArgNames"`
	InactiveReason string   `json:"inactiveReason,omitempty"`
}

// appConnectionAnswer reads the route's connection into a view; the build arguments are named, never shown.
type appConnectionAnswer struct {
	Repository     string `json:"repository"`
	InactiveReason string `json:"inactiveReason"`
	Settings       struct {
		Branch         string            `json:"branch"`
		Builder        string            `json:"builder"`
		RootDir        string            `json:"rootDir"`
		DockerfilePath string            `json:"dockerfilePath"`
		BuildArgs      map[string]string `json:"buildArgs"`
	} `json:"settings"`
}

func (a appConnectionAnswer) view() appConnectionView {
	names := make([]string, 0, len(a.Settings.BuildArgs))
	for name := range a.Settings.BuildArgs {
		names = append(names, name)
	}
	sort.Strings(names)
	return appConnectionView{Repository: a.Repository, Branch: a.Settings.Branch, Builder: a.Settings.Builder, RootDir: a.Settings.RootDir,
		DockerfilePath: a.Settings.DockerfilePath, BuildArgNames: names, InactiveReason: a.InactiveReason}
}

// keptAppSettings is the build arguments, folder and Dockerfile a connect uses: what the call names, and for
// what it leaves out, what the same repository's connection already holds, so a reconnect never wipes a
// monorepo's folder or Dockerfile.
func (c *call) keptAppSettings(ctx context.Context, path string, in connectAppRepoArgs) (map[string]string, string, string, error) {
	buildArgs, rootDir, dockerfilePath := in.BuildArgs, in.RootDir, in.DockerfilePath
	if buildArgs != nil && rootDir != "" && dockerfilePath != "" {
		return buildArgs, rootDir, dockerfilePath, nil
	}
	var current struct {
		Connection *appConnectionAnswer `json:"connection"`
	}
	if err := c.get(ctx, path+"/git", nil, &current); err != nil {
		return nil, "", "", appBuildFailure(err)
	}
	if connection := current.Connection; connection != nil && strings.EqualFold(connection.Repository, in.Repository) {
		if buildArgs == nil {
			buildArgs = connection.Settings.BuildArgs
		}
		rootDir, dockerfilePath = defaultString(rootDir, connection.Settings.RootDir), defaultString(dockerfilePath, connection.Settings.DockerfilePath)
	}
	return buildArgs, rootDir, dockerfilePath, nil
}

func connectAppRepo(ctx context.Context, c *call, in connectAppRepoArgs) (any, error) {
	path, err := appGitPath(c, in.appArgs)
	if err != nil {
		return nil, err
	}
	if in.Repository == "" {
		return nil, errors.New("repository is required, as owner/name")
	}
	buildArgs, rootDir, dockerfilePath, err := c.keptAppSettings(ctx, path, in)
	if err != nil {
		return nil, err
	}
	rootDir, dockerfilePath = clearedDot(rootDir), clearedDot(dockerfilePath)
	body := map[string]any{"repository": in.Repository, "settings": map[string]any{
		"branch": in.Branch, "builder": in.Builder, "rootDir": rootDir, "dockerfilePath": dockerfilePath, "buildArgs": buildArgs,
	}}
	var result struct {
		Connection *appConnectionAnswer `json:"connection"`
		Build      *buildView           `json:"build"`
		BuildError string               `json:"buildError"`
	}
	err = c.send(ctx, http.MethodPut, path+"/git", nil, body, &result)
	// The route offers no stable code for this refusal, so its wording is what tells it apart from a role refusal.
	if isStatus(err, http.StatusForbidden) && strings.Contains(err.Error(), sitebuilds.SignInRequired) {
		return nil, errAppSignInFirst
	}
	if err != nil {
		return nil, appBuildFailure(err)
	}
	out := map[string]any{"next": "each push to the branch now builds and deploys the app; follow a build with list_app_builds"}
	if result.Connection != nil {
		out["connection"] = result.Connection.view()
	}
	if result.Build != nil {
		out["build"] = result.Build
	}
	if result.BuildError != "" {
		out["buildError"] = result.BuildError
	}
	return out, nil
}

// clearedDot turns the "." a caller sends to clear a field into the empty value the route stores.
func clearedDot(value string) string {
	if value == "." {
		return ""
	}
	return value
}

func appGitPath(c *call, in appArgs) (string, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return "", err
	}
	return appPath(projectID, in.AppID)
}

func disconnectAppRepo(ctx context.Context, c *call, in appArgs) (any, error) {
	path, err := appGitPath(c, in)
	if err != nil {
		return nil, err
	}
	if err := c.send(ctx, http.MethodDelete, path+"/git", nil, nil, nil); err != nil {
		return nil, appBuildFailure(err)
	}
	return map[string]any{"disconnected": in.AppID, "next": "connect_app_repo connects a repository again"}, nil
}

func rebuildApp(ctx context.Context, c *call, in appArgs) (any, error) {
	path, err := appGitPath(c, in)
	if err != nil {
		return nil, err
	}
	var build buildView
	if err := c.send(ctx, http.MethodPost, path+"/builds", nil, nil, &build); err != nil {
		return nil, appBuildFailure(err)
	}
	return map[string]any{"build": build, "next": "follow it with list_app_builds"}, nil
}

func listAppBuilds(ctx context.Context, c *call, in listAppBuildsArgs) (any, error) {
	path, err := appGitPath(c, in.appArgs)
	if err != nil {
		return nil, err
	}
	if in.BuildID != "" {
		buildID, err := segment("build_id", in.BuildID)
		if err != nil {
			return nil, err
		}
		var build buildLogView
		if err := c.get(ctx, path+"/builds/"+buildID, nil, &build); err != nil {
			return nil, appBuildFailure(err)
		}
		return map[string]any{"build": build}, nil
	}
	builds := []buildView{}
	if err := c.get(ctx, path+"/builds", nil, &builds); err != nil {
		return nil, appBuildFailure(err)
	}
	return map[string]any{"builds": builds}, nil
}
